package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseArgs(t *testing.T) {
	ok := []struct {
		args []string
		want command
	}{
		{[]string{"login", "--server", "https://vault.example.com/"}, command{name: "login", server: "https://vault.example.com"}},
		{[]string{"login", "-server=http://localhost:5173", "--password", "--root", "D:/sv"}, command{name: "login", server: "http://localhost:5173", password: true, root: "D:/sv"}},
		{[]string{"start", "--headless"}, command{name: "start", headless: true}},
		{[]string{"start"}, command{name: "start"}},
		{[]string{"status"}, command{name: "status"}},
		{[]string{"logout"}, command{name: "logout"}},
		{[]string{"keys", "setup"}, command{name: "keys", args: []string{"setup"}}},
		{[]string{"vault", "create", "Tax papers"}, command{name: "vault", args: []string{"create", "Tax papers"}, role: "editor"}},
		{[]string{"vault", "share", "--role", "viewer", "Tax", "a@b.c"}, command{name: "vault", args: []string{"share", "Tax", "a@b.c"}, role: "viewer"}},
	}
	for _, tc := range ok {
		got, err := parseArgs(tc.args)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v: got %+v, %v", tc.args, got, err)
		}
	}
	bad := [][]string{
		nil,
		{"sync"},
		{"status", "--headless"},
		{"pause", "extra"},
		{"vault", "share", "--role", "owner", "x", "y"},
		{"login", "--server", "ftp://x"},
		{"login", "--server", "vault.example.com"},
		{"login", "--server", "https://x/some/path"},
	}
	for _, args := range bad {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestRunUsageExitCode(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"bogus"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage:") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestStatusNeedsRunningDaemon(t *testing.T) {
	t.Setenv("SYNCVAULT_HOME", t.TempDir())
	var out, errb bytes.Buffer
	if code := run([]string{"status"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "not running") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestPrintStatus(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	var b bytes.Buffer
	printStatus(&b, statusView{State: "syncing", Queue: 3, LastSync: now.Add(-90 * time.Second),
		Recent: []recentView{{Path: "/docs/a.txt", Action: "upload", At: now}}}, now)
	if s := b.String(); !strings.Contains(s, "syncing, 3 waiting, last sync 1m30s ago") || !strings.Contains(s, "docs/a.txt") {
		t.Fatalf("status output:\n%s", s)
	}
}
