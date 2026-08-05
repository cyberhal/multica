// Code generated from testdata/kimi-code-0.32.0-contract.json; DO NOT EDIT.

package agent

const (
	kimiSRTSupportedVersion                = "0.32.0"
	kimiSRTPackageName                     = "@moonshot-ai/kimi-code"
	kimiSRTNPMManifestRelativePath         = "package.json"
	kimiSRTNPMExecutableRelativePath       = "dist/main.mjs"
	kimiSRTNPMExecutableSize         int64 = 20975622
	kimiSRTNPMExecutableSHA256             = "b02ebfe77dda7d9f38cf61c5a923567eb7ff4f3bc914dff24b02b5fd22b4ff79"
	kimiSRTNPMManifestSize           int64 = 4348
	kimiSRTNPMManifestSHA256               = "678f0accdfdace7bf68e30811cd144e4e14377afe819fd61668398222af3f113"
	kimiSRTAgentName                       = "Kimi Code CLI"
)

type kimiSRTNativeArtifactContract struct {
	executableSize   int64
	executableSHA256 string
}

func kimiSRTNativeArtifactContractForPlatform(platform string) (kimiSRTNativeArtifactContract, bool) {
	switch platform {
	case "darwin/amd64":
		return kimiSRTNativeArtifactContract{executableSize: 165853120, executableSHA256: "cc5a0c113d59dd5cfd68c2a2c40e5a892cdec87f58ce7cea8e14d4b7379cd587"}, true
	case "darwin/arm64":
		return kimiSRTNativeArtifactContract{executableSize: 163519552, executableSHA256: "c3009019e0f8f0e6c30550643b78ebd0c91815423b915352fcd0914945950a42"}, true
	case "linux/amd64":
		return kimiSRTNativeArtifactContract{executableSize: 166333632, executableSHA256: "8f6b024adc26c8634cf742e625aa8fa77e3bcade26e293eaba03683acccaca6b"}, true
	case "linux/arm64":
		return kimiSRTNativeArtifactContract{executableSize: 163974272, executableSHA256: "59b7134d93ebc46c31194753ae5bf610dde9531f2290345915913525af6ad30d"}, true
	default:
		return kimiSRTNativeArtifactContract{}, false
	}
}
