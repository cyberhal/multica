import fs from 'node:fs';
import net from 'node:net';
import {spawn} from 'node:child_process';

const CONTROL_FD = 3;
const STATUS_FD = 4;
const SIGNAL_FD = 5;
const MAX_CONTROL_BYTES = 4 * 1024 * 1024;

function writeStatus(fd, status) {
  fs.writeSync(fd, `${JSON.stringify(status)}\n`);
}

function readControl(fd) {
  const chunks = [];
  let total = 0;
  const buffer = Buffer.allocUnsafe(64 * 1024);
  for (;;) {
    const count = fs.readSync(fd, buffer, 0, buffer.length, null);
    if (count === 0) break;
    total += count;
    if (total > MAX_CONTROL_BYTES) throw new Error('launch contract exceeds 4 MiB');
    chunks.push(Buffer.from(buffer.subarray(0, count)));
  }
  fs.closeSync(fd);
  return JSON.parse(Buffer.concat(chunks).toString('utf8'));
}

function requireString(value, name) {
  if (typeof value !== 'string' || value.length === 0) {
    throw new Error(`${name} must be a non-empty string`);
  }
  return value;
}

function validateTarget(target) {
  if (!target || typeof target !== 'object' || Array.isArray(target)) {
    throw new Error('launch contract target must be an object');
  }
  if (!Array.isArray(target.args) || target.args.some((arg) => typeof arg !== 'string')) {
    throw new Error('launch contract target.args must be a string array');
  }
  return {
    executable: requireString(target.executable, 'target.executable'),
    args: target.args,
    dir: requireString(target.dir, 'target.dir'),
  };
}

function validateControl(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new Error('launch contract must be an object');
  }
  return {
    moduleURL: requireString(value.moduleURL, 'moduleURL'),
    config: value.config,
    target: validateTarget(value.target),
  };
}

function quotePosix(value) {
  return `'${value.replaceAll("'", `'"'"'`)}'`;
}

function targetSupervisorCommand() {
  const argv = [
    '/usr/bin/env',
    'NO_PROXY=localhost,::1',
    'no_proxy=localhost,::1',
    process.execPath,
    process.argv[1],
    '--target',
  ];
  return argv.map(quotePosix).join(' ');
}

function readInitialStatus(stream) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let total = 0;
    let settled = false;
    const fail = (error) => {
      if (settled) return;
      settled = true;
      reject(error);
    };
    stream.on('data', (chunk) => {
      if (settled) {
        fs.writeSync(STATUS_FD, chunk);
        return;
      }
      total += chunk.length;
      if (total > 64 * 1024) {
        fail(new Error('target readiness exceeds 64 KiB'));
        return;
      }
      chunks.push(chunk);
      const data = Buffer.concat(chunks);
      const newline = data.indexOf(0x0a);
      if (newline < 0) return;
      settled = true;
      try {
        const status = JSON.parse(data.subarray(0, newline).toString('utf8'));
        if (newline+1 < data.length) fs.writeSync(STATUS_FD, data.subarray(newline+1));
        resolve(status);
      } catch (error) {
        reject(error);
      }
    });
    stream.once('error', fail);
    stream.once('end', () => fail(new Error('target readiness closed before acknowledgement')));
  });
}

function sanitizedEnvironment(source) {
  const env = {...source};
  for (const name of Object.keys(env)) {
    if (name.startsWith('MULTICA_SRT_')) delete env[name];
  }
  delete env.SRT_DEBUG;
  return env;
}

function signalProcessGroup(child, signal) {
  if (!child.pid) return;
  try {
    process.kill(-child.pid, signal);
  } catch (error) {
    if (error?.code !== 'ESRCH') throw error;
  }
}

function targetMain() {
  delete process.env.SRT_DEBUG;
  const target = validateTarget(readControl(CONTROL_FD));
  const child = spawn(target.executable, target.args, {
    cwd: target.dir,
    env: sanitizedEnvironment(process.env),
    shell: false,
    detached: true,
    stdio: ['inherit', 'inherit', 'inherit'],
  });
  let signalBuffer = '';
  const signalInput = new net.Socket({fd: SIGNAL_FD, readable: true, writable: false});
  signalInput.setEncoding('utf8');
  signalInput.on('data', (chunk) => {
    signalBuffer += chunk;
    for (;;) {
      const newline = signalBuffer.indexOf('\n');
      if (newline < 0) break;
      const signal = signalBuffer.slice(0, newline);
      signalBuffer = signalBuffer.slice(newline + 1);
      if (signal !== 'SIGINT' && signal !== 'SIGTERM' && signal !== 'SIGKILL') continue;
      try {
        signalProcessGroup(child, signal);
        writeStatus(STATUS_FD, {type: 'signal', signal});
      } catch {
        try {
          signalProcessGroup(child, 'SIGKILL');
        } catch {}
      }
    }
  });
  for (const signal of ['SIGINT', 'SIGTERM']) {
    process.once(signal, () => {
      if (child.exitCode === null && child.signalCode === null) {
        try {
          signalProcessGroup(child, signal);
        } catch {
          try {
            signalProcessGroup(child, 'SIGKILL');
          } catch {}
        }
      }
    });
  }
  child.once('error', () => {
    try {
      writeStatus(STATUS_FD, {type: 'ready', ok: false, error: 'target spawn failed'});
    } catch {}
    process.exit(127);
  });
  child.once('spawn', () => writeStatus(STATUS_FD, {type: 'ready', ok: true, pid: child.pid}));
  child.once('exit', (code, signal) => {
    // The runtime is the leader of a private process group. A normal leader
    // exit must not let ordinary background children outlive the task.
    try {
      signalProcessGroup(child, 'SIGKILL');
    } catch {
      process.exit(125);
      return;
    }
    if (signal) {
      process.removeAllListeners(signal);
      process.kill(process.pid, signal);
      return;
    }
    process.exit(code ?? 0);
  });
}

async function bridgeMain() {
  delete process.env.SRT_DEBUG;
  const control = validateControl(readControl(CONTROL_FD));
  const loaded = await import(control.moduleURL);
  const manager = loaded.SandboxManager;
  if (!manager || typeof manager.initialize !== 'function' ||
      typeof manager.wrapWithSandboxArgv !== 'function' ||
      typeof manager.checkDependencies !== 'function' ||
      typeof manager.cleanupAfterCommand !== 'function' ||
      typeof manager.reset !== 'function') {
    throw new Error('SRT module does not export the required SandboxManager API');
  }
  if (!loaded.SandboxRuntimeConfigSchema ||
      typeof loaded.SandboxRuntimeConfigSchema.parse !== 'function') {
    throw new Error('SRT module does not export SandboxRuntimeConfigSchema.parse');
  }

  const config = loaded.SandboxRuntimeConfigSchema.parse(control.config);
  const dependencies = await manager.checkDependencies();
  if (dependencies?.errors?.length) {
    throw new Error('SRT dependency check failed');
  }
  await manager.initialize(config, async ({host, port}) => {
    return typeof host === 'string' && Number.isInteger(port) && port > 0;
  });

  const descriptor = await manager.wrapWithSandboxArgv(
    targetSupervisorCommand(),
    undefined,
    undefined,
    undefined,
    control.target.dir,
  );
  if (!descriptor || !Array.isArray(descriptor.argv) || descriptor.argv.length === 0 ||
      descriptor.argv.some((arg) => typeof arg !== 'string')) {
    throw new Error('SRT returned an invalid spawn descriptor');
  }

  const child = spawn(descriptor.argv[0], descriptor.argv.slice(1), {
    cwd: control.target.dir,
    env: sanitizedEnvironment(descriptor.env ?? process.env),
    shell: false,
    stdio: ['inherit', 'inherit', 'inherit', 'pipe', 'pipe', 'pipe'],
  });
  const signalInput = new net.Socket({fd: SIGNAL_FD, readable: true, writable: false});
  signalInput.pipe(child.stdio[5]);

  let statusReported = false;
  const reportStatus = (status) => {
    if (statusReported) return;
    statusReported = true;
    writeStatus(STATUS_FD, status);
  };

  let finalizing = false;
  const finish = async (code, signal) => {
    if (finalizing) return;
    finalizing = true;
    manager.cleanupAfterCommand();
    await manager.reset();
    if (signal) {
      process.removeAllListeners(signal);
      process.kill(process.pid, signal);
      return;
    }
    process.exit(code ?? 0);
  };

  // SRT installs async signal listeners that reset its own resources but do
  // not terminate Node. This bridge is the process supervisor, so it replaces
  // those listeners and owns the complete forward-cleanup-exit sequence.
  for (const signal of ['SIGINT', 'SIGTERM']) {
    process.removeAllListeners(signal);
    process.once(signal, () => {
      if (child.exitCode === null && child.signalCode === null) child.kill(signal);
    });
  }

  child.once('error', () => {
    try {
      reportStatus({type: 'ready', ok: false, error: 'sandbox wrapper spawn failed'});
    } catch {}
    finish(127, null).catch(() => {
      process.stderr.write('multica-srt bridge cleanup failed\n');
      process.exit(125);
    });
  });
  child.once('spawn', () => {
    readInitialStatus(child.stdio[4]).then((status) => {
      if (!status?.ok) {
        reportStatus({type: 'ready', ok: false, error: status?.error ?? 'target supervisor rejected launch'});
        return;
      }
      if (!Number.isInteger(status.pid) || status.pid <= 0) {
        reportStatus({type: 'ready', ok: false, error: 'target supervisor returned invalid readiness'});
        return;
      }
      // The inner pid may be namespace-local on Linux. Go receives the host
      // wrapper pid and owns termination through the outer bridge tree.
      reportStatus({type: 'ready', ok: true, pid: child.pid});
    }).catch(() => {
      reportStatus({type: 'ready', ok: false, error: 'target readiness failed'});
    });
    child.stdio[3].once('error', () => {
      reportStatus({type: 'ready', ok: false, error: 'target control failed'});
    });
    child.stdio[3].end(`${JSON.stringify(control.target)}\n`);
  });
  child.once('exit', (code, signal) => {
    if (!statusReported) {
      try {
        reportStatus({type: 'ready', ok: false, error: 'sandbox wrapper exited before target readiness'});
      } catch {}
    }
    finish(code, signal).catch(() => {
      process.stderr.write('multica-srt bridge cleanup failed\n');
      process.exit(125);
    });
  });
}

const entrypoint = process.argv[2] === '--target'
  ? Promise.resolve().then(targetMain)
  : bridgeMain();

entrypoint.catch(() => {
  try {
    writeStatus(STATUS_FD, {type: 'ready', ok: false, error: 'bridge initialization failed'});
  } catch {}
  process.stderr.write('multica-srt bridge initialization failed\n');
  process.exit(126);
});
