//go:build !windows

package main

import (
	"fmt"
	"os"
)

// Only the Windows build installs itself. macOS ships a .pkg and Linux a
// .deb / install-linux.sh, which do the equivalent from outside.

func launchedAsInstaller() bool { return false }

func runInstall(bool) int { return notOnThisOS() }

func runUninstall(bool) int { return notOnThisOS() }

func notOnThisOS() int {
	fmt.Fprintln(os.Stderr, "-install / -uninstall は Windows 版のみです。"+
		"macOS は .pkg（削除は sudo remo-panel-uninstall）、"+
		"Linux は .deb か install-linux.sh を使ってください。")
	return 2
}
