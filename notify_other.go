//go:build !windows

package main

import "log"

// desktopNotify only logs on systems other than Windows.
func desktopNotify(title, body string) {
	log.Printf("%s: %s", title, body)
}
