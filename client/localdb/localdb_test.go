package localdb

import (
	"path/filepath"
	"testing"
)

func TestEntriesTreesCursorsAndUploads(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, e := range []Entry{
		{Path: "a", FileID: "1", IsDir: true},
		{Path: "a/b.txt", FileID: "2", Version: 3, Size: 5, Hash: "h", Chunks: []Chunk{{Hash: "c", Length: 5}}},
		{Path: "ab.txt", FileID: "3"},
	} {
		if err := db.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	e, ok, err := db.ByFileID("2")
	if err != nil || !ok || e.Path != "a/b.txt" || e.Version != 3 || len(e.Chunks) != 1 {
		t.Fatalf("ByFileID: %+v %v %v", e, ok, err)
	}
	kids, _ := db.Children("")
	if len(kids) != 2 {
		t.Fatalf("root children = %v", kids)
	}
	if err := db.MoveTree("a", "z"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.Get("z/b.txt"); !ok {
		t.Fatal("MoveTree did not move the child")
	}
	if _, ok, _ := db.Get("ab.txt"); !ok {
		t.Fatal("MoveTree touched a sibling sharing the prefix")
	}
	if err := db.DeleteTree("z"); err != nil {
		t.Fatal(err)
	}
	if all, _ := db.All(); len(all) != 1 || all[0].Path != "ab.txt" {
		t.Fatalf("after DeleteTree: %v", all)
	}

	if seq, _ := db.Cursor(""); seq != 0 {
		t.Fatal("new cursor not 0")
	}
	_ = db.SetCursor("", 42)
	if seq, _ := db.Cursor(""); seq != 42 {
		t.Fatalf("cursor = %d", seq)
	}

	_ = db.PutUpload(Upload{Path: "x", SessionID: "s", Size: 1, MtimeNs: 2})
	if u, ok, _ := db.GetUpload("x"); !ok || u.SessionID != "s" {
		t.Fatalf("upload %+v", u)
	}
	_ = db.DeleteUpload("x")
	if _, ok, _ := db.GetUpload("x"); ok {
		t.Fatal("upload not deleted")
	}
}

func TestMountsFollowTheirEntry(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, e := range []Entry{{Path: "Photos", FileID: "m", IsDir: true}, {Path: "Photos/x", FileID: "x"}, {Path: "Photosx", FileID: "y"}} {
		if err := db.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.PutMount("m", "ns1"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteBelow("Photos"); err != nil {
		t.Fatal(err)
	}
	if err := db.MoveTree("Photos", "Shared/Photos"); err != nil {
		t.Fatal(err)
	}
	ms, err := db.Mounts()
	if err != nil || len(ms) != 1 || ms[0] != (Mount{Path: "Shared/Photos", FileID: "m", Namespace: "ns1"}) {
		t.Fatalf("Mounts = %+v, %v", ms, err)
	}
	all, _ := db.All()
	if len(all) != 2 { // Photos/x went with DeleteBelow; Photosx is not below Photos
		t.Fatalf("entries = %+v", all)
	}
	if err := db.DeleteTree("Shared/Photos"); err != nil {
		t.Fatal(err)
	}
	if ms, _ := db.Mounts(); len(ms) != 0 {
		t.Fatalf("a mount without its entry is listed: %+v", ms)
	}
}
