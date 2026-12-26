//go:build !windows

package main

import "log"

func runTray(string) int {
	log.Print("the icon by the clock is for Windows only")
	return 1
}
