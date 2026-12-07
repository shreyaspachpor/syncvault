package tray

import "errors"

// ErrUnsupported means this build has no tray (macOS built without cgo); run headless instead.
var ErrUnsupported = errors.New("tray icon not supported in this build")

// State is what the icon and menu show.
type State struct {
	Name   string   // synced, syncing, paused, offline or error
	Queue  int      // files waiting to sync
	Recent []string // last changes, newest first, already formatted
}

// Menu wires the tray to the daemon.
type Menu struct {
	Root   string // the sync folder
	WebURL string

	State   func() State
	Updates <-chan struct{} // receive to redraw

	Pause, Resume func()

	LaunchAtLogin    bool
	SetLaunchAtLogin func(bool) error

	BandwidthKBps int // 0 = unlimited
	SetBandwidth  func(kbps int)

	Quit func() // called once when the user picks Quit
}

var bandwidthChoices = []struct {
	label string
	kbps  int
}{{"Unlimited", 0}, {"1 MB/s", 1024}, {"5 MB/s", 5 * 1024}, {"10 MB/s", 10 * 1024}}

const recentSlots = 10
