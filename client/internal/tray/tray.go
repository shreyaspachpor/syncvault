//go:build !darwin || cgo

package tray

import (
	"context"
	"fmt"

	"fyne.io/systray"
)

// Run shows the tray icon and blocks until Quit is picked or ctx ends.
// On macOS it must be called from the main goroutine.
func Run(ctx context.Context, m Menu) error {
	systray.Run(func() { onReady(ctx, m) }, func() {})
	return nil
}

func onReady(ctx context.Context, m Menu) {
	systray.SetTitle("")
	status := systray.AddMenuItem("SyncVault", "")
	status.Disable()
	systray.AddSeparator()
	openFolder := systray.AddMenuItem("Open SyncVault folder", m.Root)
	openWeb := systray.AddMenuItem("Open web app", m.WebURL)
	recent := systray.AddMenuItem("Recent changes", "Last 10 changes")
	slots := make([]*systray.MenuItem, recentSlots)
	for i := range slots {
		slots[i] = recent.AddSubMenuItem("", "")
		slots[i].Disable()
		slots[i].Hide()
	}
	pause := systray.AddMenuItem("Pause syncing", "")
	settings := systray.AddMenuItem("Settings", "")
	launch := settings.AddSubMenuItemCheckbox("Launch at login", "", m.LaunchAtLogin)
	bw := settings.AddSubMenuItem("Bandwidth limit", "Applies to uploads and downloads")
	bwItems := make([]*systray.MenuItem, len(bandwidthChoices))
	for i, c := range bandwidthChoices {
		bwItems[i] = bw.AddSubMenuItemCheckbox(c.label, "", c.kbps == m.BandwidthKBps)
	}
	systray.AddSeparator()
	quit := systray.AddMenuItem("Quit SyncVault", "")

	redraw := func() {
		s := m.State()
		label := map[string]string{"synced": "Up to date", "syncing": "Syncing", "paused": "Paused", "offline": "Offline", "error": "Error"}[s.Name]
		if s.Name == "syncing" && s.Queue > 0 {
			label = fmt.Sprintf("Syncing %d", s.Queue)
		}
		systray.SetIcon(iconFor(s.Name))
		systray.SetTooltip("SyncVault: " + label)
		systray.SetTitle(map[bool]string{true: label, false: ""}[s.Name == "syncing"]) // macOS/Linux show a count next to the icon
		status.SetTitle(label)
		if s.Name == "paused" {
			pause.SetTitle("Resume syncing")
		} else {
			pause.SetTitle("Pause syncing")
		}
		for i, it := range slots {
			if i < len(s.Recent) {
				it.SetTitle(s.Recent[i])
				it.Show()
			} else {
				it.Hide()
			}
		}
	}
	redraw()

	for i := range bwItems {
		go func(i int) {
			for range bwItems[i].ClickedCh {
				for j, it := range bwItems {
					if j == i {
						it.Check()
					} else {
						it.Uncheck()
					}
				}
				m.SetBandwidth(bandwidthChoices[i].kbps)
			}
		}(i)
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				systray.Quit()
				return
			case <-m.Updates:
				redraw()
			case <-openFolder.ClickedCh:
				_ = Open(m.Root)
			case <-openWeb.ClickedCh:
				_ = Open(m.WebURL)
			case <-pause.ClickedCh:
				if m.State().Name == "paused" {
					m.Resume()
				} else {
					m.Pause()
				}
				redraw()
			case <-launch.ClickedCh:
				want := !launch.Checked()
				if m.SetLaunchAtLogin(want) == nil {
					if want {
						launch.Check()
					} else {
						launch.Uncheck()
					}
				}
			case <-quit.ClickedCh:
				m.Quit()
				systray.Quit()
				return
			}
		}
	}()
}
