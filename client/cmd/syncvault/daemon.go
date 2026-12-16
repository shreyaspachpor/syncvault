package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	ctl "github.com/shreyaspachpor/syncvault/client/internal/control"
	"github.com/shreyaspachpor/syncvault/client/internal/logging"
	"github.com/shreyaspachpor/syncvault/client/internal/tray"
	"github.com/shreyaspachpor/syncvault/client/internal/vault"
	"github.com/shreyaspachpor/syncvault/client/syncengine"
)

// statusView is what `syncvault status` and the tray show; it is the control API's JSON.
type statusView struct {
	State    string       `json:"state"`
	Queue    int          `json:"queue"`
	LastSync time.Time    `json:"last_sync"`
	Errors   []string     `json:"errors,omitempty"`
	Recent   []recentView `json:"recent,omitempty"`
}

type recentView struct {
	Path   string    `json:"path"`
	Action string    `json:"action"`
	At     time.Time `json:"at"`
}

func view(s syncengine.Status) statusView {
	v := statusView{State: s.State, Queue: s.Queue, LastSync: s.LastSync, Errors: s.Errors}
	for _, c := range s.Recent {
		v.Recent = append(v.Recent, recentView(c))
	}
	return v
}

func start(c command, dir string, out io.Writer) error {
	// shortcut: probing the control API means two `start`s racing in the same instant could both
	// pass; a lock file would close that gap if it ever matters.
	if ctl.Running(dir) {
		return errors.New("SyncVault is already running")
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	ts, err := tokenSource(cfg)
	if err != nil {
		return err
	}
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	log, rot := logging.New(logDir, slog.LevelInfo)
	defer func() { _ = rot.Close() }()

	host, _ := os.Hostname()
	chunks := api.New(cfg.Server, ts) // every engine's chunk transfers go through this client's limiter
	chunks.SetBandwidth(cfg.BandwidthKBps)
	d, err := syncengine.NewSyncer(
		syncengine.Config{Root: cfg.Root, StateDir: dir, DeviceID: ts.DeviceID(), ServerURL: cfg.Server, DeviceName: host},
		syncengine.Deps{TokenSource: ts, API: chunks, Logger: log, Vaults: &vault.Manager{Server: api.New(cfg.Server, ts), Store: vault.OSStore{Server: cfg.Server}}},
	)
	if err != nil {
		return err
	}
	stop, err := ctl.Start(dir, ctl.Handlers{
		Status:    func() any { return view(d.Status()) },
		Pause:     d.Pause,
		Resume:    d.Resume,
		Conflicts: d.Conflicts,
	})
	if err != nil {
		return err
	}
	defer stop()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- d.Run(ctx); cancel() }()

	updates := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-d.Events():
				if ev.Kind == syncengine.ConflictCreated {
					tray.Notify("SyncVault: conflicting edits", "Both versions were kept: "+filepath.Base(ev.Path))
				}
				select {
				case updates <- struct{}{}:
				default: // a redraw is already pending
				}
			}
		}
	}()

	_, _ = fmt.Fprintf(out, "Syncing %s with %s\n", cfg.Root, cfg.Server)
	if !c.headless {
		var mu sync.Mutex // the tray's handlers run on its goroutines
		err := tray.Run(ctx, tray.Menu{
			Root:          cfg.Root,
			WebURL:        cfg.Server,
			State:         func() tray.State { return trayState(view(d.Status())) },
			Updates:       updates,
			Pause:         d.Pause,
			Resume:        d.Resume,
			LaunchAtLogin: cfg.LaunchAtLogin,
			SetLaunchAtLogin: func(on bool) error {
				mu.Lock()
				defer mu.Unlock()
				if err := tray.SetLaunchAtLogin(on); err != nil {
					log.Warn("launch at login", "err", err)
					return err
				}
				cfg.LaunchAtLogin = on
				return saveConfig(dir, cfg)
			},
			BandwidthKBps: cfg.BandwidthKBps,
			SetBandwidth: func(kbps int) {
				mu.Lock()
				defer mu.Unlock()
				cfg.BandwidthKBps = kbps
				chunks.SetBandwidth(kbps)
				_ = saveConfig(dir, cfg)
			},
			Quit: cancel,
		})
		if errors.Is(err, tray.ErrUnsupported) {
			_, _ = fmt.Fprintln(out, "No tray in this build; running headless (Ctrl+C to stop).")
		}
	}
	<-ctx.Done()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func trayState(s statusView) tray.State {
	recent := make([]string, 0, len(s.Recent))
	for _, r := range s.Recent {
		recent = append(recent, r.Action+" "+r.Path)
	}
	return tray.State{Name: s.State, Queue: s.Queue, Recent: recent}
}

// control runs status, pause, resume and conflicts against the running daemon.
func control(name, dir string, out io.Writer) error {
	c, err := ctl.Dial(dir)
	if err != nil {
		return err
	}
	switch name {
	case "pause":
		if err := c.Pause(); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "Paused.")
	case "resume":
		if err := c.Resume(); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "Resumed.")
	case "conflicts":
		cs, err := c.Conflicts()
		if err != nil {
			return err
		}
		if len(cs) == 0 {
			_, _ = fmt.Fprintln(out, "No conflicts.")
		}
		for _, p := range cs {
			_, _ = fmt.Fprintln(out, p)
		}
	default:
		var s statusView
		if err := c.Status(&s); err != nil {
			return err
		}
		printStatus(out, s, time.Now())
	}
	return nil
}

func printStatus(out io.Writer, s statusView, now time.Time) {
	line := s.State
	if s.Queue > 0 {
		line += fmt.Sprintf(", %d waiting", s.Queue)
	}
	if !s.LastSync.IsZero() {
		line += fmt.Sprintf(", last sync %s ago", now.Sub(s.LastSync).Round(time.Second))
	}
	_, _ = fmt.Fprintln(out, line)
	for _, e := range s.Errors {
		_, _ = fmt.Fprintln(out, "error: "+e)
	}
	if len(s.Recent) > 0 {
		_, _ = fmt.Fprintln(out, "recent:")
	}
	for _, r := range s.Recent {
		_, _ = fmt.Fprintf(out, "  %s %-8s %s\n", r.At.Local().Format("15:04"), r.Action, strings.TrimPrefix(r.Path, "/"))
	}
}
