import fs from 'node:fs';
import net from 'node:net';
import {spawn} from 'node:child_process';
import {createHash} from 'node:crypto';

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
    executableSHA256: validateSHA256(target.executableSHA256),
    args: target.args,
    dir: requireString(target.dir, 'target.dir'),
    env: validateEnvironment(target.env, 'target.env'),
    baseEnv: validateEnvironment(target.baseEnv, 'target.baseEnv'),
  };
}

function validateSHA256(value) {
  if (value === undefined || value === '') return '';
  if (typeof value !== 'string' || !/^[0-9a-f]{64}$/.test(value)) {
    throw new Error('target.executableSHA256 must be a lowercase SHA-256 digest');
  }
  return value;
}

function verifyTargetExecutable(target) {
  if (target.executableSHA256 === '') return;
  const stat = fs.lstatSync(target.executable);
  if (!stat.isFile() || stat.isSymbolicLink()) {
    throw new Error('target executable is not a regular non-symlink file');
  }
  if (fs.realpathSync(target.executable) !== target.executable) {
    throw new Error('target executable canonical path changed');
  }
  const digest = createHash('sha256').update(fs.readFileSync(target.executable)).digest('hex');
  if (digest !== target.executableSHA256) {
    throw new Error('target executable digest changed');
  }
}

function validateEnvironment(entries, name) {
  if (!Array.isArray(entries)) throw new Error(`${name} must be a string array`);
  for (const entry of entries) {
    if (typeof entry !== 'string' || entry.includes('\0')) {
      throw new Error(`${name} contains an invalid entry`);
    }
    const separator = entry.indexOf('=');
    if (separator <= 0) {
      throw new Error(`${name} contains an invalid entry`);
    }
  }
  return entries;
}

function validateControl(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new Error('launch contract must be an object');
  }
  return {
    moduleURL: requireString(value.moduleURL, 'moduleURL'),
    config: value.config,
    allowUnmatchedNetwork: value.allowUnmatchedNetwork === true,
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

function environmentObject(entries) {
  const environment = Object.create(null);
  for (const entry of entries) {
    const separator = entry.indexOf('=');
    environment[entry.slice(0, separator)] = entry.slice(separator + 1);
  }
  return environment;
}

// These names are generated by the pinned SRT 0.0.67 wrapper. Preserve them
// even when a generated value happens to equal the daemon baseline; otherwise
// target custom env could replace the network mediator or injected CA.
const sandboxManagedEnvironment = new Set([
  'SANDBOX_RUNTIME',
  'NODE_EXTRA_CA_CERTS',
  'SSL_CERT_FILE',
  'CURL_CA_BUNDLE',
  'REQUESTS_CA_BUNDLE',
  'PIP_CERT',
  'GIT_SSL_CAINFO',
  'AWS_CA_BUNDLE',
  'CARGO_HTTP_CAINFO',
  'DENO_CERT',
  'CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE',
  'NIX_SSL_CERT_FILE',
  'NO_PROXY',
  'no_proxy',
  'HTTP_PROXY',
  'HTTPS_PROXY',
  'http_proxy',
  'https_proxy',
  'ALL_PROXY',
  'all_proxy',
  'GRPC_PROXY',
  'grpc_proxy',
  'GIT_CONFIG_PARAMETERS',
  'GIT_SSH_COMMAND',
  'FTP_PROXY',
  'ftp_proxy',
  'RSYNC_PROXY',
  'DOCKER_HTTP_PROXY',
  'DOCKER_HTTPS_PROXY',
  'CLOUDSDK_PROXY_TYPE',
  'CLOUDSDK_PROXY_ADDRESS',
  'CLOUDSDK_PROXY_PORT',
  'CLOUDSDK_PROXY_USERNAME',
  'CLOUDSDK_PROXY_PASSWORD',
  'CLAUDE_CODE_HOST_HTTP_PROXY_PORT',
  'CLAUDE_CODE_HOST_SOCKS_PROXY_PORT',
]);

function isSandboxManagedEnvironment(name) {
  return sandboxManagedEnvironment.has(name) ||
    name === 'GIT_CONFIG_COUNT' ||
    name.startsWith('GIT_CONFIG_KEY_') ||
    name.startsWith('GIT_CONFIG_VALUE_');
}

function targetEnvironment(target) {
  const requested = sanitizedEnvironment(environmentObject(target.env));
  const baseline = environmentObject(target.baseEnv);
  const wrapped = sanitizedEnvironment(process.env);
  for (const [name, value] of Object.entries(wrapped)) {
    if (isSandboxManagedEnvironment(name) ||
        !Object.hasOwn(baseline, name) || baseline[name] !== value) {
      requested[name] = value;
    }
  }
  return requested;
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
  // This supervisor runs inside the final SRT wrapper. Verify immediately
  // before Node resolves target.executable for spawn, not during Go Prepare.
  verifyTargetExecutable(target);
  const child = spawn(target.executable, target.args, {
    cwd: target.dir,
    env: targetEnvironment(target),
    shell: false,
    detached: true,
    stdio: ['inherit', 'inherit', 'inherit'],
  });
  let forcedKillInFlight = false;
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
        forcedKillInFlight = signal === 'SIGKILL';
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
    if (forcedKillInFlight) {
      // Keep the supervisor and status pipe alive long enough for the outer
      // bridge to forward the synchronous KILL acknowledgement and run its
      // bounded SandboxManager cleanup before Go applies the outer fallback.
      setTimeout(() => process.exit(128 + 9), 250);
      return;
    }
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
  const askCallback = control.allowUnmatchedNetwork
    ? async ({host, port}) => typeof host === 'string' && Number.isInteger(port) && port > 0
    : undefined;
  await manager.initialize(config, askCallback);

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
