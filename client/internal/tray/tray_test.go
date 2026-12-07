package tray

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"strings"
	"testing"
)

func TestPNGToICO(t *testing.T) {
	var p bytes.Buffer
	img := iconFor("synced")
	if bytes.HasPrefix(img, []byte{0, 0, 1, 0}) { // Windows: unwrap and check the PNG inside
		if n := binary.LittleEndian.Uint32(img[14:18]); int(n) != len(img)-22 {
			t.Fatalf("ICO size field %d, payload %d", n, len(img)-22)
		}
		img = img[22:]
	}
	p.Write(img)
	if _, err := png.Decode(&p); err != nil {
		t.Fatalf("icon is not a PNG: %v", err)
	}
	ico := pngToICO([]byte("PNGDATA"))
	if !bytes.Equal(ico[:6], []byte{0, 0, 1, 0, 1, 0}) || ico[6] != 32 || !bytes.HasSuffix(ico, []byte("PNGDATA")) {
		t.Fatalf("bad ICO header: % x", ico[:22])
	}
}

func TestLaunchFileQuotesExecutable(t *testing.T) {
	path, content := launchFile("linux", "/home/a", "", `/opt/my "sync"/$vault`)
	if path != "/home/a/.config/autostart/syncvault.desktop" && !strings.HasSuffix(path, "syncvault.desktop") {
		t.Fatalf("path %s", path)
	}
	if !strings.Contains(content, `Exec="/opt/my \"sync\"/\$vault" start`) {
		t.Fatalf("Exec line not quoted:\n%s", content)
	}
	_, plist := launchFile("darwin", "/Users/a", "", `/Apps/A&B<C>`)
	if !strings.Contains(plist, `<string>/Apps/A&amp;B&lt;C&gt;</string><string>start</string>`) {
		t.Fatalf("plist not escaped:\n%s", plist)
	}
}
