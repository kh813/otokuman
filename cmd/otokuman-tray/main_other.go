//go:build !windows

package main

import (
	"fmt"
	"os"

	"otokuman/internal/tray"
	"otokuman/internal/version"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(version.String())
			return
		case "--selftest", "selftest":
			for _, st := range []tray.StatusState{tray.StateRunning, tray.StateDegraded, tray.StateStopped} {
				if _, err := tray.RenderIconPNG(st); err != nil {
					fmt.Fprintf(os.Stderr, "selftest failed: %v\n", err)
					os.Exit(1)
				}
			}
			fmt.Println("otokuman-tray selftest: OK")
			return
		}
	}
	fmt.Fprintln(os.Stderr, "otokuman-tray is a Windows system tray application.")
	os.Exit(1)
}
