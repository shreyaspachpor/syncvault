package main

import (
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	pkgnames "github.com/shreyaspachpor/syncvault/pkg/names"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// Conflict rule: an edit to a file deleted elsewhere wins, and the file comes back with the new version,
// along with the deleted folders above it (but not their other contents).
func TestEditWinsOverDelete(t *testing.T) {
	tok, ns := user(t)
	docs, err := mkdir(t, tok, "", "Docs")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := doUpload(t, tok, upload{parent: docs.GetId(), name: "a.txt"}, []byte("v1"))
	doUpload(t, tok, upload{parent: docs.GetId(), name: "other.txt"}, []byte("other"))
	if err := del(t, tok, docs.GetId(), false); err != nil {
		t.Fatal(err)
	}

	// A device that had not seen the delete commits an edit on version 1.
	res, _ := doUpload(t, tok, upload{fileID: a.GetFile().GetId(), base: 1}, []byte("v2, edited offline"))
	if res.GetConflictedCopy() || res.GetVersionNo() != 2 || res.GetFile().GetId() != a.GetFile().GetId() {
		t.Fatalf("edit after delete: %+v", res)
	}
	if got := names(list(t, tok, "").GetEntries()); !slices.Equal(got, []string{"Docs"}) {
		t.Fatalf("root = %v, want Docs recreated", got)
	}
	if got := names(list(t, tok, docs.GetId()).GetEntries()); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("Docs = %v, want only the edited file back", got)
	}
	if string(download(t, tok, a.GetFile().GetId())) != "v2, edited offline" {
		t.Fatal("wrong content after revive")
	}
	if _, ok := trash(t, tok)["other.txt"]; !ok {
		t.Fatal("other.txt should still be in the trash")
	}
	var actions []string
	for _, r := range changeLog(t, ns) {
		actions = append(actions, r.action)
	}
	if want := []string{"restore", "restore", "update"}; !slices.Equal(actions[len(actions)-3:], want) {
		t.Fatalf("change log tail = %v, want %v", actions, want)
	}
	refsConsistent(t, ns)
}

// Conflict rule: a folder deleted while it holds unsynced (new) files is recreated around them; if a live
// folder took its name meanwhile, the recreated one gets a "restored" name.
func TestNewFileRecreatesDeletedFolder(t *testing.T) {
	tok, _ := user(t)
	inbox, err := mkdir(t, tok, "", "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, inbox.GetId(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := mkdir(t, tok, "", "Inbox"); err != nil { // someone made a new Inbox meanwhile
		t.Fatal(err)
	}
	res, _ := doUpload(t, tok, upload{parent: inbox.GetId(), name: "new.txt"}, []byte("written offline"))
	if res.GetConflictedCopy() || res.GetFile().GetParentId() != inbox.GetId() {
		t.Fatalf("upload into deleted folder: %+v", res)
	}
	root := names(list(t, tok, "").GetEntries())
	if len(root) != 2 || !slices.Contains(root, "Inbox") || !slices.ContainsFunc(root, func(n string) bool {
		return strings.HasPrefix(n, "Inbox (restored ")
	}) {
		t.Fatalf("root = %v, want Inbox and a restored Inbox", root)
	}

	// Permanently deleted: nothing to revive, so the upload is refused.
	gone, err := mkdir(t, tok, "", "Gone")
	if err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, gone.GetId(), false); err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, gone.GetId(), true); err != nil {
		t.Fatal(err)
	}
	refs, _ := chunkRefs([]byte("x"))
	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{ParentId: gone.GetId(), Name: "x", Size: 1, Chunks: refs}, tok))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("upload into purged folder: %v", err)
	}
}

// Conflict rule: a new file whose name is already taken is saved as a conflicted copy.
func TestNewFileNameTakenMakesConflictedCopy(t *testing.T) {
	tok, _ := user(t)
	doUpload(t, tok, upload{name: "same.txt"}, []byte("first"))
	res, _ := doUpload(t, tok, upload{name: "same.txt"}, []byte("second"))
	if !res.GetConflictedCopy() || !pkgnames.IsConflict(res.GetFile().GetName()) {
		t.Fatalf("got %+v", res.GetFile())
	}
}
