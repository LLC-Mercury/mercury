// Package pyruntime is Mercury's built-in, managed Python: it downloads a
// portable CPython (python-build-standalone), keeps one virtual environment
// of libraries chosen in the console, and runs the code of "Python" flow
// steps in short-lived processes with limits.
//
// It is optional: until an operator installs it nothing is downloaded,
// started or kept in memory.
package pyruntime

import (
	"runtime"
)

// Release is the pinned python-build-standalone release. The assets below
// are the "install_only" CPython 3.12 builds of that release; their SHA-256
// sums come from the release's SHA256SUMS file and are checked before
// anything is extracted.
const (
	Release       = "20261215"
	PythonVersion = "3.12.16"
	// DownloadBase is where assets are fetched from.
	DownloadBase = "https://github.com/astral-sh/python-build-standalone/releases/download"
)

// Asset is one downloadable build.
type Asset struct {
	Name   string // file name, as in the release
	SHA256 string // lower-case hex
}

// assets by GOOS/GOARCH.
var assets = map[string]Asset{
	"windows/amd64": {"cpython-3.12.16+20261215-x86_64-pc-windows-msvc-install_only.tar.gz", "b5bd28026facbca690b9bd546d98e638a1fa9351298de0896f0d31073c4e7a81"},
	"linux/amd64":   {"cpython-3.12.16+20261215-x86_64-unknown-linux-gnu-install_only.tar.gz", "bcf13b51a5db1de95ae4e72498c0d46f14dd79a7fee55b58cb7f4166687b9093"},
	"linux/arm64":   {"cpython-3.12.16+20261215-aarch64-unknown-linux-gnu-install_only.tar.gz", "71bdb4f0109369e12e46517eaf12b0b665164afa7742845e7bca9344ae66e7ae"},
	"darwin/amd64":  {"cpython-3.12.16+20261215-x86_64-apple-darwin-install_only.tar.gz", "b97d29d167d50b9e266b853edfcf8a2ff7923fb063cdf72c7e8f62e4ea9fc2f6"},
	"darwin/arm64":  {"cpython-3.12.16+20261215-aarch64-apple-darwin-install_only.tar.gz", "8f49cf65aeaf5f9e412ba809c8fd298bdd062e51995dcbe68fc566d70495ead4"},
}

// AssetFor returns the build for a platform.
func AssetFor(goos, goarch string) (Asset, bool) {
	a, ok := assets[goos+"/"+goarch]
	return a, ok
}

// CurrentAsset is AssetFor the platform Mercury runs on.
func CurrentAsset() (Asset, bool) { return AssetFor(runtime.GOOS, runtime.GOARCH) }
