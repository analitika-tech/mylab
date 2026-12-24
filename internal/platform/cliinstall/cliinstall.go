// Package cliinstall has the commands that install labctl from a master
// (REL-03): one place for labctl's own warning about its version, for the web
// UI's page, and for the served docs' Install labctl, docs/site/cli/install.md, which a test compares with it.
package cliinstall

import "strings"

// The places that the commands install labctl to.
const (
	unixPath = "/usr/local/bin/labctl"
	// windowsDir is the user's own, so that it takes no administrator.
	windowsDir = `$env:LOCALAPPDATA\Programs\labctl`
)

// DownloadPath returns the path of the download of labctl for the platform,
// whose OS and architecture are as Go names them, below a master's URL.
func DownloadPath(goos, arch string) string {
	return "/api/v1/cli/downloads/" + goos + "/" + arch
}

// Command returns the command that installs the labctl of the master at the
// URL for the platform: for a shell on macOS and Linux, and for PowerShell on
// Windows. Running it again updates labctl.
//
// On macOS and Linux, it downloads to a file of the current directory, and
// install replaces the old program by it: macOS kills a program whose file was
// written over. On Windows, it replaces the program in the user's own
// directory.
func Command(masterURL, goos, arch string) string {
	from := masterURL + DownloadPath(goos, arch)
	if goos == "windows" {
		return `$d = "` + windowsDir + `"; New-Item -ItemType Directory -Force $d | Out-Null; ` +
			`Invoke-WebRequest -UseBasicParsing ` + powerShellQuote(from) + ` -OutFile "$d\labctl.exe"`
	}
	return "curl -fsSo labctl " + shellQuote(from) + " && sudo mkdir -p /usr/local/bin && sudo install -m 0755 labctl " + unixPath + " && rm labctl"
}

// PathCommand returns the command that adds the directory that Command
// installs to on Windows to the user's Path, which is needed once. It's "" for
// the other systems, whose shells look in /usr/local/bin.
func PathCommand(goos string) string {
	if goos != "windows" {
		return ""
	}
	return `[Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path', 'User') + ";` + windowsDir + `", 'User')`
}

// CheckCommand returns the command that checks the labctl that Command
// installed against its SHA-256, in hex. It prints "OK" after the file's name,
// or True on Windows.
func CheckCommand(goos, sha256 string) string {
	switch goos {
	case "windows":
		return `(Get-FileHash "` + windowsDir + `\labctl.exe").Hash -eq ` + powerShellQuote(sha256)
	case "darwin":
		return "echo " + shellQuote(sha256+"  "+unixPath) + " | shasum -a 256 -c"
	}
	return "echo " + shellQuote(sha256+"  "+unixPath) + " | sha256sum -c"
}

// shellQuote returns s as a word of a POSIX shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// powerShellQuote returns s as a string of PowerShell.
func powerShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
