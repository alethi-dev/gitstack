//go:build mage

package main

import "strings"

func trim(b []byte) string { return strings.TrimSpace(string(b)) }

func boolUpDown(b bool) string {
	if b {
		return "up"
	}
	return "down"
}
