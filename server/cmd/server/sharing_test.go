package main

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

type acct struct{ tok, root, id, email string }

func newAccount(t *testing.T) acct {
	t.Helper()
	email := newEmail()
	s := register(t, email, "linux").Msg.GetSession()
	a := acct{tok: s.GetAccessToken(), id: s.GetUserId(), email: email}
	if err := pool.QueryRow(t.Context(), `SELECT root_namespace_id::text FROM users WHERE id = $1`, a.id).Scan(&a.root); err != nil {
		t.Fatal(err)
	}
	return a
}

func shareFolder(t *testing.T, tok, folder string, invites ...*v1.Invite) (*v1.ShareFolderResponse, error) {
	t.Helper()
	res, err := sharec.ShareFolder(t.Context(), bearer(&v1.ShareFolderRequest{FolderId: folder, Invites: invites}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func sharedWithMe(t *testing.T, tok string) []*v1.SharedFolder {
	t.Helper()
	res, err := sharec.ListSharedWithMe(t.Context(), bearer(&v1.ListSharedWithMeRequest{}, tok))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.GetFolders()
}

func listNS(t *testing.T, tok, ns string) ([]*v1.FileInfo, error) {
	t.Helper()
	res, err := filec.ListFolder(t.Context(), bearer(&v1.ListFolderRequest{NamespaceId: ns}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetEntries(), nil
}

func mkdirIn(t *testing.T, tok, ns, name string) (*v1.FileInfo, error) {
	t.Helper()
	res, err := filec.CreateFolder(t.Context(), bearer(&v1.CreateFolderRequest{NamespaceId: ns, Name: name}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetFolder(), nil
}

func move(t *testing.T, tok, id, parent string) (*v1.FileInfo, error) {
	t.Helper()
	res, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: id, NewParentId: parent}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetFile(), nil
}

// sharedSetup: the owner shares Docs/Photos (holding a.txt) with an editor and a viewer.
type sharedSetup struct {
	owner, editor, viewer acct
	docs, photos, a       *v1.FileInfo
	ns                    string
	data                  []byte
}

func setupShare(t *testing.T) sharedSetup {
	t.Helper()
	s := sharedSetup{owner: newAccount(t), editor: newAccount(t), viewer: newAccount(t)}
	var err error
	if s.docs, err = mkdir(t, s.owner.tok, "", "Docs"); err != nil {
		t.Fatal(err)
	}
	if s.photos, err = mkdir(t, s.owner.tok, s.docs.GetId(), "Photos"); err != nil {
		t.Fatal(err)
	}
	s.data = bytes.Repeat([]byte("holiday photo "), 80_000)
	c, _ := doUpload(t, s.owner.tok, upload{parent: s.photos.GetId(), name: "a.txt"}, s.data)
	s.a = c.GetFile()
	if _, err := mkdir(t, s.viewer.tok, "", "photos"); err != nil { // forces the viewer's mount to get a suffix
		t.Fatal(err)
	}
	res, err := shareFolder(t, s.owner.tok, s.photos.GetId(),
		&v1.Invite{Email: s.editor.email, Role: "editor"}, &v1.Invite{Email: strings.ToUpper(s.viewer.email), Role: "viewer"})
	if err != nil {
		t.Fatalf("share: %v", err)
	}
	s.ns = res.GetNamespaceId()
	if len(res.GetMembers()) != 3 || res.GetMembers()[0].GetRole() != "owner" {
		t.Fatalf("members: %v", res.GetMembers())
	}
	return s
}

func TestShareFolderMountsAndRoles(t *testing.T) {
	// An upload of a.txt's next version, started before the share, cannot commit into the old namespace.
	s := sharedSetup{owner: newAccount(t), editor: newAccount(t), viewer: newAccount(t)}
	docs, _ := mkdir(t, s.owner.tok, "", "Docs")
	photos, _ := mkdir(t, s.owner.tok, docs.GetId(), "Photos")
	data := bytes.Repeat([]byte("holiday photo "), 80_000)
	a, _ := doUpload(t, s.owner.tok, upload{parent: photos.GetId(), name: "a.txt"}, data)
	refs, _ := chunkRefs([]byte("edit"))
	pending, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{FileId: a.GetFile().GetId(), BaseVersion: 1, Size: 4, Chunks: refs}, s.owner.tok))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mkdir(t, s.viewer.tok, "", "photos"); err != nil {
		t.Fatal(err)
	}
	res, err := shareFolder(t, s.owner.tok, photos.GetId(),
		&v1.Invite{Email: s.editor.email, Role: "editor"}, &v1.Invite{Email: s.viewer.email, Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	ns := res.GetNamespaceId()
	for _, m := range pending.Msg.GetMissing() {
		put(t, m, []byte("edit"))
	}
	_, err = upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: pending.Msg.GetSessionId()}, s.owner.tok))
	wantCode(t, err, connect.CodeFailedPrecondition)

	// The owner's folder keeps its id and path and now opens the shared namespace.
	if got := list(t, s.owner.tok, docs.GetId()).GetEntries(); len(got) != 1 || got[0].GetId() != photos.GetId() {
		t.Fatalf("owner's Docs: %v", names(got))
	}
	inside := list(t, s.owner.tok, photos.GetId()).GetEntries()
	if !slices.Equal(names(inside), []string{"a.txt"}) || inside[0].GetNamespaceId() != ns || inside[0].GetId() != a.GetFile().GetId() {
		t.Fatalf("inside the mount: %v", inside)
	}

	// Members get a mount at the top of their root; a clash adds "(from Owner)".
	for _, c := range []struct {
		acct       acct
		name, role string
	}{{s.editor, "Photos", "editor"}, {s.viewer, "Photos (from Tester)", "viewer"}} {
		sw := sharedWithMe(t, c.acct.tok)
		if len(sw) != 1 || sw[0].GetNamespaceId() != ns || sw[0].GetMountName() != c.name || sw[0].GetRole() != c.role || sw[0].GetOwnerDisplayName() != "Tester" {
			t.Fatalf("shared with %s: %v", c.role, sw)
		}
		root := list(t, c.acct.tok, "").GetEntries()
		i := slices.IndexFunc(root, func(f *v1.FileInfo) bool { return f.GetId() == sw[0].GetMountId() })
		if i < 0 || root[i].GetName() != c.name || !root[i].GetIsDir() {
			t.Fatalf("%s's root: %v", c.role, names(root))
		}
		if got := list(t, c.acct.tok, sw[0].GetMountId()).GetEntries(); !slices.Equal(names(got), []string{"a.txt"}) {
			t.Fatalf("%s opening the mount: %v", c.role, names(got))
		}
		if !bytes.Equal(download(t, c.acct.tok, a.GetFile().GetId()), data) {
			t.Fatalf("%s download", c.role)
		}
	}
	if sw := sharedWithMe(t, s.owner.tok); len(sw) != 1 || sw[0].GetRole() != "owner" || sw[0].GetMountId() != photos.GetId() || sw[0].GetMountName() != "Photos" {
		t.Fatalf("owner's shares: %v", sw)
	}

	// Chunk references moved with the files; the editor's upload is charged to the owner.
	refsConsistent(t, s.owner.root)
	refsConsistent(t, ns)
	before := usedBytes(t, ns)
	b, _ := doUpload(t, s.editor.tok, upload{ns: ns, name: "b.txt"}, bytes.Repeat([]byte("editor bytes "), 50_000))
	if b.GetFile().GetNamespaceId() != ns || usedBytes(t, ns) <= before || usedBytes(t, s.editor.root) != 0 {
		t.Fatal("editor upload not charged to the owner")
	}
	if got := list(t, s.owner.tok, photos.GetId()).GetEntries(); !slices.Equal(names(got), []string{"a.txt", "b.txt"}) {
		t.Fatalf("owner sees: %v", names(got))
	}

	// The change logs: the root lost the subtree and the folder became a mount; the share starts with it.
	actions := func(ns string) []string {
		var out []string
		for _, r := range changeLog(t, ns) {
			out = append(out, r.action)
		}
		return out
	}
	if got := actions(s.owner.root); !slices.Equal(got[len(got)-2:], []string{"delete", "move"}) {
		t.Fatalf("owner root log: %v", got)
	}
	if got := actions(ns); got[0] != "create" {
		t.Fatalf("share log: %v", got)
	}
	if got := actions(s.editor.root); !slices.Equal(got, []string{"create"}) {
		t.Fatalf("editor root log: %v", got)
	}
}

func TestSharePermissionsForEveryRPC(t *testing.T) {
	s := setupShare(t)
	outsider := newAccount(t)
	aID := s.a.GetId()
	refs, _ := chunkRefs([]byte("x"))
	link, err := linkc.CreateLink(t.Context(), bearer(&v1.CreateLinkRequest{FileId: aID}, s.owner.tok))
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]func(tok string) error{
		"ListFolder": func(tok string) error { _, err := listNS(t, tok, s.ns); return err },
		"Stat": func(tok string) error {
			_, err := filec.Stat(t.Context(), bearer(&v1.StatRequest{FileId: aID}, tok))
			return err
		},
		"GetDownloadPlan": func(tok string) error {
			_, err := filec.GetDownloadPlan(t.Context(), bearer(&v1.GetDownloadPlanRequest{FileId: aID}, tok))
			return err
		},
		"ListVersions": func(tok string) error {
			_, err := filec.ListVersions(t.Context(), bearer(&v1.ListVersionsRequest{FileId: aID}, tok))
			return err
		},
		"ListTrash": func(tok string) error {
			_, err := filec.ListTrash(t.Context(), bearer(&v1.ListTrashRequest{NamespaceId: s.ns}, tok))
			return err
		},
		"ListChanges": func(tok string) error {
			_, err := syncc.ListChanges(t.Context(), bearer(&v1.ListChangesRequest{NamespaceId: s.ns}, tok))
			return err
		},
		"GetTreeHash": func(tok string) error {
			_, err := syncc.GetTreeHash(t.Context(), bearer(&v1.GetTreeHashRequest{NamespaceId: s.ns}, tok))
			return err
		},
		"ListMembers": func(tok string) error {
			_, err := sharec.ListMembers(t.Context(), bearer(&v1.ListMembersRequest{NamespaceId: s.ns}, tok))
			return err
		},
	}
	writes := map[string]func(tok string) error{
		"CreateFolder": func(tok string) error { _, err := mkdirIn(t, tok, s.ns, "new"); return err },
		"Move": func(tok string) error {
			_, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: aID, NewName: "renamed.txt"}, tok))
			return err
		},
		"Delete": func(tok string) error { return del(t, tok, aID, false) },
		"StartUpload": func(tok string) error {
			_, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: s.ns, Name: "x", Size: 1, Chunks: refs}, tok))
			return err
		},
		"RestoreVersion":   func(tok string) error { _, err := restoreVersion(t, tok, aID, 1); return err },
		"RestoreFromTrash": func(tok string) error { _, err := untrash(t, tok, aID); return err },
		"CreateLink": func(tok string) error {
			_, err := linkc.CreateLink(t.Context(), bearer(&v1.CreateLinkRequest{FileId: aID}, tok))
			return err
		},
	}
	owners := map[string]func(tok string) error{
		"ShareFolder": func(tok string) error {
			folder := s.photos.GetId() // a member shares through their own mount
			if sw := sharedWithMe(t, tok); len(sw) > 0 {
				folder = sw[0].GetMountId()
			}
			_, err := shareFolder(t, tok, folder, &v1.Invite{Email: outsider.email, Role: "viewer"})
			return err
		},
		"UpdateMemberRole": func(tok string) error {
			_, err := sharec.UpdateMemberRole(t.Context(), bearer(&v1.UpdateMemberRoleRequest{NamespaceId: s.ns, UserId: s.viewer.id, Role: "editor"}, tok))
			return err
		},
		"RemoveMember": func(tok string) error {
			_, err := sharec.RemoveMember(t.Context(), bearer(&v1.RemoveMemberRequest{NamespaceId: s.ns, UserId: s.viewer.id}, tok))
			return err
		},
	}
	for name, call := range calls {
		wantCode(t, call(outsider.tok), connect.CodeNotFound)
		if err := call(s.viewer.tok); err != nil {
			t.Errorf("viewer %s: %v", name, err)
		}
	}
	for name, call := range writes {
		err := call(outsider.tok)
		if connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("outsider %s: %v", name, err)
		}
		if err := call(s.viewer.tok); connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("viewer %s: %v", name, err)
		}
	}
	for name, call := range owners {
		if err := call(s.editor.tok); connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("editor %s: %v", name, err)
		}
		if err := call(outsider.tok); connect.CodeOf(err) != connect.CodeNotFound && connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("outsider %s: %v", name, err)
		}
	}
	_, err = linkc.RevokeLink(t.Context(), bearer(&v1.RevokeLinkRequest{LinkId: link.Msg.GetLink().GetId()}, s.editor.tok))
	wantCode(t, err, connect.CodeNotFound)

	// Editors can write.
	if _, err := mkdirIn(t, s.editor.tok, s.ns, "from editor"); err != nil {
		t.Fatal(err)
	}
	if _, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: aID, NewName: "renamed.txt"}, s.editor.tok)); err != nil {
		t.Fatal(err)
	}
}

func TestShareMembershipChanges(t *testing.T) {
	s := setupShare(t)
	late := newAccount(t)

	// Inviting through the mount adds members; inviting an existing member changes their role.
	res, err := shareFolder(t, s.owner.tok, s.photos.GetId(), &v1.Invite{Email: late.email, Role: "viewer"}, &v1.Invite{Email: s.viewer.email, Role: "editor"})
	if err != nil || res.GetNamespaceId() != s.ns || len(res.GetMembers()) != 4 {
		t.Fatalf("re-share: %v %v", err, res)
	}
	if _, err := mkdirIn(t, s.viewer.tok, s.ns, "now an editor"); err != nil {
		t.Fatal(err)
	}
	up, err := sharec.UpdateMemberRole(t.Context(), bearer(&v1.UpdateMemberRoleRequest{NamespaceId: s.ns, UserId: s.viewer.id, Role: "viewer"}, s.owner.tok))
	if err != nil || up.Msg.GetMember().GetRole() != "viewer" {
		t.Fatalf("update role: %v", err)
	}
	_, err = mkdirIn(t, s.viewer.tok, s.ns, "denied")
	wantCode(t, err, connect.CodePermissionDenied)
	_, err = sharec.UpdateMemberRole(t.Context(), bearer(&v1.UpdateMemberRoleRequest{NamespaceId: s.ns, UserId: s.owner.id, Role: "viewer"}, s.owner.tok))
	wantCode(t, err, connect.CodeFailedPrecondition)

	// Bad invites.
	_, err = shareFolder(t, s.owner.tok, s.photos.GetId(), &v1.Invite{Email: "nobody@example.com", Role: "viewer"})
	wantCode(t, err, connect.CodeNotFound)
	_, err = shareFolder(t, s.owner.tok, s.photos.GetId(), &v1.Invite{Email: late.email, Role: "owner"})
	wantCode(t, err, connect.CodeInvalidArgument)
	_, err = shareFolder(t, s.owner.tok, s.photos.GetId(), &v1.Invite{Email: s.owner.email, Role: "viewer"})
	wantCode(t, err, connect.CodeInvalidArgument)
	// Nested shares and files are refused.
	inner, err := mkdirIn(t, s.owner.tok, s.ns, "inner")
	if err != nil {
		t.Fatal(err)
	}
	_, err = shareFolder(t, s.owner.tok, inner.GetId(), &v1.Invite{Email: late.email, Role: "viewer"})
	wantCode(t, err, connect.CodeFailedPrecondition)
	_, err = shareFolder(t, s.owner.tok, s.docs.GetId(), &v1.Invite{Email: late.email, Role: "viewer"})
	wantCode(t, err, connect.CodeFailedPrecondition) // Docs contains the Photos mount
	_, err = shareFolder(t, s.owner.tok, s.a.GetId())
	wantCode(t, err, connect.CodeInvalidArgument)

	// Removing a member deletes their mount and their access.
	if _, err := sharec.RemoveMember(t.Context(), bearer(&v1.RemoveMemberRequest{NamespaceId: s.ns, UserId: s.viewer.id}, s.owner.tok)); err != nil {
		t.Fatal(err)
	}
	if len(sharedWithMe(t, s.viewer.tok)) != 0 || slices.Contains(names(list(t, s.viewer.tok, "").GetEntries()), "Photos (from Tester)") {
		t.Fatal("viewer still has the share")
	}
	_, err = listNS(t, s.viewer.tok, s.ns)
	wantCode(t, err, connect.CodeNotFound)
	if log := changeLog(t, s.viewer.root); log[len(log)-1].action != "delete" {
		t.Fatalf("viewer root log: %v", log)
	}

	// Members can leave; the owner cannot.
	if _, err := sharec.LeaveShare(t.Context(), bearer(&v1.LeaveShareRequest{NamespaceId: s.ns}, s.editor.tok)); err != nil {
		t.Fatal(err)
	}
	if len(sharedWithMe(t, s.editor.tok)) != 0 {
		t.Fatal("editor still has the share")
	}
	_, err = sharec.LeaveShare(t.Context(), bearer(&v1.LeaveShareRequest{NamespaceId: s.ns}, s.owner.tok))
	wantCode(t, err, connect.CodeFailedPrecondition)
	_, err = sharec.LeaveShare(t.Context(), bearer(&v1.LeaveShareRequest{NamespaceId: s.owner.root}, s.owner.tok))
	wantCode(t, err, connect.CodeNotFound) // a root namespace is not a share
	ms, err := sharec.ListMembers(t.Context(), bearer(&v1.ListMembersRequest{NamespaceId: s.ns}, late.tok))
	if err != nil || len(ms.Msg.GetMembers()) != 2 {
		t.Fatalf("members after leaving: %v", err)
	}
}

func TestMoveAcrossNamespaces(t *testing.T) {
	s := setupShare(t)
	mount := sharedWithMe(t, s.editor.tok)[0].GetMountId()

	// The editor moves a folder with a file from their root into the share.
	dir, _ := mkdir(t, s.editor.tok, "", "Mine")
	data := bytes.Repeat([]byte("editor's own file "), 60_000)
	f, _ := doUpload(t, s.editor.tok, upload{parent: dir.GetId(), name: "own.txt"}, data)
	moved, err := move(t, s.editor.tok, dir.GetId(), mount)
	if err != nil {
		t.Fatalf("move into share: %v", err)
	}
	if moved.GetNamespaceId() != s.ns || moved.GetName() != "Mine" || moved.GetParentId() != "" {
		t.Fatalf("moved: %v", moved)
	}
	got := list(t, s.owner.tok, moved.GetId()).GetEntries()
	if len(got) != 1 || got[0].GetName() != "own.txt" || !bytes.Equal(download(t, s.owner.tok, got[0].GetId()), data) {
		t.Fatalf("moved contents: %v", names(got))
	}
	if _, ok := trash(t, s.editor.tok)["Mine"]; !ok {
		t.Fatal("source not in the editor's trash")
	}
	_, err = filec.Stat(t.Context(), bearer(&v1.StatRequest{FileId: f.GetFile().GetId()}, s.editor.tok))
	wantCode(t, err, connect.CodeNotFound)
	refsConsistent(t, s.ns)
	refsConsistent(t, s.editor.root)

	// Out of the share to the top of the editor's root.
	res, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: got[0].GetId(), NewNamespaceId: s.editor.root}, s.editor.tok))
	if err != nil || res.Msg.GetFile().GetNamespaceId() != s.editor.root || res.Msg.GetFile().GetParentId() != "" {
		t.Fatalf("move out: %v", err)
	}
	// A viewer cannot move into the share; moving a mount into a share is refused.
	mine, _ := mkdir(t, s.viewer.tok, "", "viewer's")
	_, err = move(t, s.viewer.tok, mine.GetId(), sharedWithMe(t, s.viewer.tok)[0].GetMountId())
	wantCode(t, err, connect.CodePermissionDenied)
	other := setupShare(t)
	_, err = shareFolder(t, other.owner.tok, other.photos.GetId(), &v1.Invite{Email: s.editor.email, Role: "editor"})
	if err != nil {
		t.Fatal(err)
	}
	var otherMount string
	for _, sf := range sharedWithMe(t, s.editor.tok) {
		if sf.GetNamespaceId() == other.ns {
			otherMount = sf.GetMountId()
		}
	}
	_, err = move(t, s.editor.tok, otherMount, mount)
	wantCode(t, err, connect.CodeFailedPrecondition)
	// Name clash at the destination.
	if _, err := mkdirIn(t, s.editor.tok, s.ns, "clash"); err != nil {
		t.Fatal(err)
	}
	c, _ := mkdir(t, s.editor.tok, "", "clash")
	_, err = move(t, s.editor.tok, c.GetId(), mount)
	wantReason(t, err, connect.CodeAlreadyExists, v1.ErrorReason_ERROR_REASON_NAME_TAKEN)
}

func setQuota(t *testing.T, userID string, quota int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE users SET quota_bytes = $2 WHERE id = $1`, userID, quota); err != nil {
		t.Fatal(err)
	}
}

func usage(t *testing.T, tok string) *v1.GetUsageResponse {
	t.Helper()
	res, err := acctc.GetUsage(t.Context(), bearer(&v1.GetUsageRequest{}, tok))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func TestQuotaEnforcedAndReported(t *testing.T) {
	u := newAccount(t)
	if q := usage(t, u.tok); q.GetQuotaBytes() != 5<<30 || q.GetUsedBytes() != 0 {
		t.Fatalf("new acct usage: %v", q)
	}
	var buf bytes.Buffer
	for i := range 100_000 { // ~3 MiB of compressible, non-repeating lines
		fmt.Fprintf(&buf, "line %d of compressible text\n", i)
	}
	text := buf.Bytes()
	doUpload(t, u.tok, upload{name: "one.txt"}, text)
	doUpload(t, u.tok, upload{name: "copy.txt"}, text) // dedups: no new bytes
	q := usage(t, u.tok)
	if q.GetLogicalBytes() != int64(2*len(text)) || q.GetUniqueBytes() != int64(len(text)) || q.GetUsedBytes() >= q.GetUniqueBytes() || q.GetUsedBytes() == 0 {
		t.Fatalf("usage: %v", q)
	}

	// StartUpload refuses what cannot fit.
	setQuota(t, u.id, q.GetUsedBytes()+100)
	big := make([]byte, 300_000) // incompressible
	_, _ = rand.NewChaCha8([32]byte{7}).Read(big)
	refs, _ := chunkRefs(big)
	_, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{Name: "big.bin", Size: int64(len(big)), Chunks: refs}, u.tok))
	wantReason(t, err, connect.CodeResourceExhausted, v1.ErrorReason_ERROR_REASON_QUOTA_EXCEEDED)
	// A dedup'd upload needs no space and still works.
	doUpload(t, u.tok, upload{name: "third copy.txt"}, text)

	// Commit re-checks: the quota shrinks between start and commit, and nothing is written.
	setQuota(t, u.id, 1<<30)
	refs, stored := chunkRefs(big)
	start, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{Name: "big.bin", Size: int64(len(big)), Chunks: refs}, u.tok))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range start.Msg.GetMissing() {
		put(t, m, stored[m.GetHash()])
	}
	setQuota(t, u.id, q.GetUsedBytes()+100)
	_, err = upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: start.Msg.GetSessionId()}, u.tok))
	wantReason(t, err, connect.CodeResourceExhausted, v1.ErrorReason_ERROR_REASON_QUOTA_EXCEEDED)
	if slices.Contains(names(list(t, u.tok, "").GetEntries()), "big.bin") || usage(t, u.tok).GetUsedBytes() != q.GetUsedBytes() {
		t.Fatal("an over-quota commit left data behind")
	}
	refsConsistent(t, u.root)

	// A move into a share is charged to the share's owner.
	s := setupShare(t)
	setQuota(t, s.owner.id, usedBytes(t, s.ns))
	f, _ := doUpload(t, s.editor.tok, upload{name: "big.bin"}, big)
	_, err = move(t, s.editor.tok, f.GetFile().GetId(), sharedWithMe(t, s.editor.tok)[0].GetMountId())
	wantReason(t, err, connect.CodeResourceExhausted, v1.ErrorReason_ERROR_REASON_QUOTA_EXCEEDED)
	if _, err := filec.Stat(t.Context(), bearer(&v1.StatRequest{FileId: f.GetFile().GetId()}, s.editor.tok)); err != nil {
		t.Fatal("a failed move lost the source")
	}
}

// fetch GETs a public link URL and returns status, body and headers.
func fetch(t *testing.T, c *http.Client, path string) (int, string, http.Header) {
	t.Helper()
	res, err := c.Get(srv.URL + path) //nolint:noctx // test helper
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return res.StatusCode, string(body), res.Header
}

func jarClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

func createLink(t *testing.T, tok string, req *v1.CreateLinkRequest) *v1.CreateLinkResponse {
	t.Helper()
	res, err := linkc.CreateLink(t.Context(), bearer(req, tok))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func TestPublicLinks(t *testing.T) {
	resetLimits(t)
	tok, _ := user(t)
	data := bytes.Repeat([]byte("public bytes "), 70_000)
	f, _ := doUpload(t, tok, upload{name: "report final.pdf"}, data)
	id := f.GetFile().GetId()
	c := jarClient(t)

	// A plain link: page, then download with the file's name.
	l := createLink(t, tok, &v1.CreateLinkRequest{FileId: id, MaxDownloads: 2})
	if !strings.HasPrefix(l.GetUrlPath(), "/s/") || len(l.GetUrlPath()) != 3+43 || l.GetLink().GetHasPassword() {
		t.Fatalf("link: %v", l)
	}
	code, body, res := fetch(t, c, l.GetUrlPath())
	if code != http.StatusOK || !strings.Contains(body, "report final.pdf") || res.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("page: %d", code)
	}
	code, body, res = fetch(t, c, l.GetUrlPath()+"?dl=1")
	if code != http.StatusOK || body != string(data) || !strings.Contains(res.Get("Content-Disposition"), `filename="report final.pdf"`) {
		t.Fatalf("download: %d %q", code, res.Get("Content-Disposition"))
	}
	fetch(t, c, l.GetUrlPath()+"?dl=1")
	if code, _, _ := fetch(t, c, l.GetUrlPath()+"?dl=1"); code != http.StatusNotFound {
		t.Fatalf("download over the limit: %d", code)
	}
	if code, _, _ := fetch(t, c, l.GetUrlPath()); code != http.StatusNotFound {
		t.Fatal("a used-up link still opens")
	}
	if code, _, _ := fetch(t, c, "/s/not-a-real-token"); code != http.StatusNotFound {
		t.Fatal("unknown token")
	}

	// Revoked and expired links are 404.
	r := createLink(t, tok, &v1.CreateLinkRequest{FileId: id})
	if _, err := linkc.RevokeLink(t.Context(), bearer(&v1.RevokeLinkRequest{LinkId: r.GetLink().GetId()}, tok)); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := fetch(t, c, r.GetUrlPath()); code != http.StatusNotFound {
		t.Fatal("revoked link opens")
	}
	e := createLink(t, tok, &v1.CreateLinkRequest{FileId: id, ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))})
	if _, err := pool.Exec(t.Context(), `UPDATE public_links SET expires_at = now() - interval '1 second' WHERE id = $1`, e.GetLink().GetId()); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := fetch(t, c, e.GetUrlPath()); code != http.StatusNotFound {
		t.Fatal("expired link opens")
	}
	_, err := linkc.CreateLink(t.Context(), bearer(&v1.CreateLinkRequest{FileId: id, ExpiresAt: timestamppb.New(time.Now().Add(-time.Hour))}, tok))
	wantCode(t, err, connect.CodeInvalidArgument)

	// Password: form first, wrong password 401, right password unlocks this browser only.
	p := createLink(t, tok, &v1.CreateLinkRequest{FileId: id, Password: "open sesame"})
	if code, body, _ := fetch(t, c, p.GetUrlPath()); code != http.StatusOK || !strings.Contains(body, `<label for="password">`) || strings.Contains(body, "report final") {
		t.Fatalf("locked page: %d", code)
	}
	if code, _, _ := fetch(t, c, p.GetUrlPath()+"?dl=1"); code != http.StatusOK {
		t.Fatal("locked download should show the form")
	}
	post := func(pw string) int {
		res, err := c.PostForm(srv.URL+p.GetUrlPath()+"/unlock", url.Values{"password": {pw}}) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if post("wrong") != http.StatusUnauthorized {
		t.Fatal("wrong password accepted")
	}
	if post("open sesame") != http.StatusOK { // 303 straight to the download
		t.Fatal("right password refused")
	}
	if code, body, _ := fetch(t, c, p.GetUrlPath()+"?dl=1"); code != http.StatusOK || body != string(data) {
		t.Fatalf("unlocked download: %d", code)
	}
	if code, body, _ := fetch(t, jarClient(t), p.GetUrlPath()+"?dl=1"); code != http.StatusOK || body == string(data) {
		t.Fatal("unlock cookie leaked to another browser")
	}

	// Folder links list their folder and serve files inside it, nothing outside.
	dir, _ := mkdir(t, tok, "", "Album")
	sub, _ := mkdir(t, tok, dir.GetId(), "Day 1")
	in, _ := doUpload(t, tok, upload{parent: sub.GetId(), name: "pic.jpg"}, []byte("jpeg"))
	fl := createLink(t, tok, &v1.CreateLinkRequest{FileId: dir.GetId()})
	if code, body, _ := fetch(t, c, fl.GetUrlPath()); code != http.StatusOK || !strings.Contains(body, "Day 1") {
		t.Fatalf("folder page: %d", code)
	}
	if code, body, _ := fetch(t, c, fl.GetUrlPath()+"?f="+sub.GetId()); code != http.StatusOK || !strings.Contains(body, "pic.jpg") {
		t.Fatalf("subfolder page: %d", code)
	}
	if code, body, _ := fetch(t, c, fl.GetUrlPath()+"?f="+in.GetFile().GetId()+"&dl=1"); code != http.StatusOK || body != "jpeg" {
		t.Fatalf("file in folder: %d", code)
	}
	if code, _, _ := fetch(t, c, fl.GetUrlPath()+"?f="+id+"&dl=1"); code != http.StatusNotFound {
		t.Fatal("a folder link served a file outside the folder")
	}

	ls, err := linkc.ListLinks(t.Context(), bearer(&v1.ListLinksRequest{FileId: id}, tok))
	if err != nil || len(ls.Msg.GetLinks()) != 4 || ls.Msg.GetLinks()[0].GetId() != p.GetLink().GetId() {
		t.Fatalf("list links: %v", err)
	}
	if !slices.ContainsFunc(ls.Msg.GetLinks(), func(l *v1.Link) bool { return l.GetRevoked() }) {
		t.Fatal("revoked link not marked")
	}
}

func TestAccountProfileAndDeletion(t *testing.T) {
	resetLimits(t)
	s := setupShare(t)
	res, err := acctc.UpdateProfile(t.Context(), bearer(&v1.UpdateProfileRequest{DisplayName: "  Asha  "}, s.owner.tok))
	if err != nil || res.Msg.GetDisplayName() != "Asha" {
		t.Fatalf("update profile: %v", err)
	}
	if sw := sharedWithMe(t, s.editor.tok); sw[0].GetOwnerDisplayName() != "Asha" {
		t.Fatal("display name not shown to members")
	}
	_, err = acctc.UpdateProfile(t.Context(), bearer(&v1.UpdateProfileRequest{DisplayName: " "}, s.owner.tok))
	wantCode(t, err, connect.CodeInvalidArgument)

	_, err = acctc.DeleteAccount(t.Context(), bearer(&v1.DeleteAccountRequest{Password: "wrong password"}, s.owner.tok))
	wantCode(t, err, connect.CodePermissionDenied)
	_, err = acctc.DeleteAccount(t.Context(), bearer(&v1.DeleteAccountRequest{}, s.owner.tok))
	wantCode(t, err, connect.CodeInvalidArgument)
	if _, err := acctc.DeleteAccount(t.Context(), bearer(&v1.DeleteAccountRequest{Password: "correct horse"}, s.owner.tok)); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// The members lose the share and its mount; the owner's sessions stop working.
	if len(sharedWithMe(t, s.editor.tok)) != 0 || len(list(t, s.editor.tok, "").GetEntries()) != 0 {
		t.Fatal("editor still sees the deleted owner's share")
	}
	if log := changeLog(t, s.editor.root); log[len(log)-1].action != "delete" {
		t.Fatal("no delete change for the member's mount")
	}
	_, err = acctc.GetUsage(t.Context(), bearer(&v1.GetUsageRequest{}, s.owner.tok))
	wantCode(t, err, connect.CodeUnauthenticated)
	if _, err := login(t, s.owner.email, "correct horse", device("linux")); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("login after delete: %v", err)
	}
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM namespaces WHERE id = $1 OR id = $2`, s.ns, s.owner.root).Scan(&n); err != nil || n != 0 {
		t.Fatal("namespaces left behind")
	}
}

// Streams that watch all of a user's namespaces follow membership changes made on any instance.
func TestWatchFollowsMembershipChanges(t *testing.T) {
	owner, member := newAccount(t), newAccount(t)
	ownerStream := watch(t, syncc, owner.tok)   // instance A
	memberStream := watch(t, syncB, member.tok) // instance B
	is := func(ns string) func(*v1.WatchChangesResponse) bool {
		return func(m *v1.WatchChangesResponse) bool { return m.GetNamespaceId() == ns }
	}
	waitFor(t, ownerStream, 5*time.Second, is(owner.root))
	waitFor(t, memberStream, 5*time.Second, is(member.root))

	dir, _ := mkdir(t, owner.tok, "", "Live")
	res, err := shareFolder(t, owner.tok, dir.GetId(), &v1.Invite{Email: member.email, Role: "editor"})
	if err != nil {
		t.Fatal(err)
	}
	ns := res.GetNamespaceId()
	// Both streams start watching the new namespace and get its current seq to catch up from.
	first := waitFor(t, ownerStream, 5*time.Second, is(ns)).GetSeq()
	waitFor(t, memberStream, 5*time.Second, is(ns))

	doUpload(t, member.tok, upload{ns: ns, name: "pushed.txt"}, []byte("live"))
	waitFor(t, ownerStream, 5*time.Second, func(m *v1.WatchChangesResponse) bool {
		return m.GetNamespaceId() == ns && m.GetSeq() > first
	})
	waitFor(t, memberStream, 5*time.Second, func(m *v1.WatchChangesResponse) bool {
		return m.GetNamespaceId() == ns && m.GetSeq() > first
	})

	// After leaving, the member's stream no longer gets the share's events: a commit there is published
	// before one in the member's root, so it would arrive first.
	if _, err := sharec.LeaveShare(t.Context(), bearer(&v1.LeaveShareRequest{NamespaceId: ns}, member.tok)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, memberStream, 5*time.Second, is(member.root)) // the mount's delete in their root
	time.Sleep(500 * time.Millisecond)                       // the stream re-reads its namespaces asynchronously
	doUpload(t, owner.tok, upload{ns: ns, name: "after.txt"}, []byte("private again"))
	doUpload(t, member.tok, upload{name: "mine.txt"}, []byte("own"))
	waitFor(t, memberStream, 5*time.Second, func(m *v1.WatchChangesResponse) bool {
		if m.GetNamespaceId() == ns {
			t.Fatal("a member who left still receives the share's events")
		}
		return m.GetNamespaceId() == member.root
	})
}
