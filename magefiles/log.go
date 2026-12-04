//go:build mage

package main

import "go.uber.org/zap"

func initLog() {
	l, _ := zap.NewDevelopment()
	zap.ReplaceGlobals(l)
}
