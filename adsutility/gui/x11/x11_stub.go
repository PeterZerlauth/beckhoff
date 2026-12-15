//go:build !linux

// Package x11 presents a gui.Frame on an X11 window — the backend half of
// the AdsUtil GUI. Outside Linux there is no X11 backend; Run reports the
// missing backend instead.
package x11

import (
	"errors"

	"github.com/PeterZerlauth/beckhoff/adsutility/gui"
)

// Run always fails outside Linux: the AdsUtil GUI needs an X11 display.
func Run(title string, width, height int, draw func(*gui.Frame) bool, ticking func() bool) error {
	return errors.New("x11: the AdsUtil GUI needs X11 (linux only)")
}
