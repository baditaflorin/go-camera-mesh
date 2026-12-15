package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

const pw = "correct horse battery staple"

func open(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func clock(s *Store, start time.Time) *time.Time {
	now := start
	s.now = func() time.Time { return now }
	return &now
}

func TestUsersAndLogin(t *testing.T) {
	s, _ := open(t)
	if s.HasUsers() {
		t.Fatal("fresh store has users")
	}
	if _, err := s.CreateUser("al", Owner, pw); !errors.Is(err, ErrInvalid) {
		t.Errorf("short name: %v", err)
	}
	if _, err := s.CreateUser("alice", Owner, "short"); !errors.Is(err, ErrInvalid) {
		t.Errorf("short password: %v", err)
	}
	if _, err := s.CreateUser("alice", "admin", pw); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad role: %v", err)
	}
	u, err := s.CreateUser("Alice", Owner, pw)
	if err != nil || u.Name != "Alice" {
		t.Fatalf("%v %v", u, err)
	}
	if _, err := s.CreateUser("alice", Viewer, pw); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate (case-insensitive): %v", err)
	}
	if got, err := s.Authenticate("ALICE", pw); err != nil || got.ID != u.ID {
		t.Errorf("login: %v %v", got, err)
	}
	for _, c := range [][2]string{{"alice", "wrong password!!"}, {"nobody", pw}, {"", ""}} {
		if _, err := s.Authenticate(c[0], c[1]); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%v: %v", c, err)
		}
	}
	for _, x := range s.Users() {
		if x.PassHash != "" {
			t.Error("Users() leaks the password hash")
		}
	}
}

func TestSessionsExpireAndEnd(t *testing.T) {
	s, _ := open(t)
	now := clock(s, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	owner, _ := s.CreateUser("owner1", Owner, pw)
	viewer, _ := s.CreateUser("viewer1", Viewer, pw)

	c, _ := s.NewSession(viewer.ID)
	if u, ok := s.UserForSession(c); !ok || u.ID != viewer.ID || u.PassHash != "" {
		t.Fatalf("fresh session: %v %v", u, ok)
	}
	if _, ok := s.UserForSession("not a session"); ok {
		t.Error("garbage cookie accepted")
	}
	if _, ok := s.UserForSession(""); ok {
		t.Error("empty cookie accepted")
	}
	// idle: a request every 11 h keeps it alive, 13 h of silence kills it
	*now = now.Add(11 * time.Hour)
	if _, ok := s.UserForSession(c); !ok {
		t.Fatal("session died within the idle limit")
	}
	*now = now.Add(13 * time.Hour)
	if _, ok := s.UserForSession(c); ok {
		t.Error("idle session survived")
	}
	// absolute: kept busy, it still ends after 7 days
	c2, _ := s.NewSession(owner.ID)
	for i := 0; i < 8*2; i++ {
		*now = now.Add(11 * time.Hour)
		if _, ok := s.UserForSession(c2); !ok {
			break
		}
	}
	if _, ok := s.UserForSession(c2); ok {
		t.Error("session outlived its absolute limit")
	}
	// logout, disable, delete end sessions at once
	c3, _ := s.NewSession(viewer.ID)
	s.EndSession(c3)
	if _, ok := s.UserForSession(c3); ok {
		t.Error("logged-out session works")
	}
	c4, _ := s.NewSession(viewer.ID)
	if err := s.SetDisabled(viewer.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.UserForSession(c4); ok {
		t.Error("disabled user's session works")
	}
	if _, err := s.Authenticate("viewer1", pw); !errors.Is(err, ErrBadLogin) {
		t.Error("disabled user can log in")
	}
	_ = s.SetDisabled(viewer.ID, false)
	c5, _ := s.NewSession(viewer.ID)
	if err := s.DeleteUser(viewer.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.UserForSession(c5); ok {
		t.Error("deleted user's session works")
	}
}

func TestLastOwnerIsProtected(t *testing.T) {
	s, _ := open(t)
	a, _ := s.CreateUser("owner1", Owner, pw)
	if err := s.DeleteUser(a.ID); !errors.Is(err, ErrLastOwner) {
		t.Errorf("delete last owner: %v", err)
	}
	if err := s.SetDisabled(a.ID, true); !errors.Is(err, ErrLastOwner) {
		t.Errorf("disable last owner: %v", err)
	}
	b, _ := s.CreateUser("owner2", Owner, pw)
	if err := s.DeleteUser(a.ID); err != nil {
		t.Errorf("delete with another owner: %v", err)
	}
	if err := s.DeleteUser(b.ID); !errors.Is(err, ErrLastOwner) {
		t.Errorf("now b is last: %v", err)
	}
	if err := s.DeleteUser("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestSetupAndUserInvites(t *testing.T) {
	s, _ := open(t)
	now := clock(s, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	tok, exp, err := s.NewInvite(KindSetup, "", "", nil, "")
	if err != nil || !exp.Equal(now.Add(SetupTTL).UTC()) {
		t.Fatalf("%v %v", exp, err)
	}
	// a user invite token cannot be used as a setup token and vice versa
	if _, err := s.Join(tok, KindUser, "mallory", pw); !errors.Is(err, ErrNotFound) {
		t.Errorf("setup token as user invite: %v", err)
	}
	// ...and that failed try did not spend it? it did not match the kind, so it must still work
	u, err := s.Join(tok, KindSetup, "first-owner", pw)
	if err != nil || u.Role != Owner {
		t.Fatalf("setup: %v %v", u, err)
	}
	if _, err := s.Join(tok, KindSetup, "second", pw); !errors.Is(err, ErrNotFound) {
		t.Errorf("setup token reused: %v", err)
	}
	// setup is closed once there are users, even with a fresh token
	tok2, _, _ := s.NewInvite(KindSetup, "", "", nil, "")
	if _, err := s.Join(tok2, KindSetup, "second", pw); !errors.Is(err, ErrNotFound) {
		t.Errorf("setup after first user: %v", err)
	}
	// user invites: fixed role, one use, expiry
	vt, _, _ := s.NewInvite(KindUser, "", Viewer, nil, u.ID)
	v, err := s.Join(vt, KindUser, "viewer-1", pw)
	if err != nil || v.Role != Viewer {
		t.Fatalf("user invite: %v %v", v, err)
	}
	if _, err := s.Join(vt, KindUser, "viewer-2", pw); !errors.Is(err, ErrNotFound) {
		t.Errorf("user invite reused: %v", err)
	}
	et, _, _ := s.NewInvite(KindUser, "", Viewer, nil, u.ID)
	*now = now.Add(UserInviteTTL + time.Minute)
	if _, err := s.Join(et, KindUser, "late-one", pw); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired invite: %v", err)
	}
	if _, _, err := s.NewInvite(KindUser, "", "root", nil, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad role in invite: %v", err)
	}
	// a taken name does not create a second account and does not spend the invite
	nt, _, _ := s.NewInvite(KindUser, "", Viewer, nil, u.ID)
	if _, err := s.Join(nt, KindUser, "VIEWER-1", pw); !errors.Is(err, ErrExists) {
		t.Errorf("taken name: %v", err)
	}
	if _, err := s.Join(nt, KindUser, "viewer-3", pw); err != nil {
		t.Errorf("invite spent by a name clash: %v", err)
	}
}

func TestDeviceEnrollmentAndAuth(t *testing.T) {
	s, _ := open(t)
	now := clock(s, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	checks := []protocol.Check{{ID: "c1", Type: protocol.TypePersonPresence}}
	if _, _, err := s.NewInvite(KindDevice, "bad<name>", "", checks, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad phone name: %v", err)
	}
	if _, _, err := s.NewInvite(KindDevice, "porch", "", []protocol.Check{{ID: "c1", Type: "telepathy"}}, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad checks: %v", err)
	}
	tok, _, _ := s.NewInvite(KindDevice, "porch", "", checks, "someone")
	d, secret, err := s.Enroll(tok)
	if err != nil || d.Name != "porch" || d.Rev != 1 || len(d.Checks) != 1 || d.SecretHash != "" {
		t.Fatalf("%+v %v", d, err)
	}
	if _, _, err := s.Enroll(tok); !errors.Is(err, ErrNotFound) {
		t.Errorf("enroll token reused: %v", err)
	}
	if got, ok := s.AuthDevice(d.ID, secret); !ok || got.Name != "porch" {
		t.Errorf("right secret: %v %v", got, ok)
	}
	for _, c := range [][2]string{{d.ID, "wrong"}, {d.ID, ""}, {"nope", secret}, {"", ""}} {
		if _, ok := s.AuthDevice(c[0], c[1]); ok {
			t.Errorf("accepted %v", c)
		}
	}
	// a taken phone name does not spend the invite either
	if got, ok := s.AuthDevice(d.ID, secret); !ok || got == nil {
		t.Fatal("auth")
	}
	// a device invite is not a user invite
	tok2, _, _ := s.NewInvite(KindDevice, "porch", "", nil, "")
	if _, _, err := s.Enroll(tok2); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate phone name: %v", err)
	}
	tok3, _, _ := s.NewInvite(KindDevice, "hall", "", nil, "")
	if _, err := s.Join(tok3, KindUser, "intruder1", pw); !errors.Is(err, ErrNotFound) {
		t.Errorf("device token as user invite: %v", err)
	}
	// expiry
	tok4, _, _ := s.NewInvite(KindDevice, "attic", "", nil, "")
	*now = now.Add(DeviceInviteTTL + time.Second)
	if _, _, err := s.Enroll(tok4); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired phone invite: %v", err)
	}
	// checks and revocation
	d2, err := s.SetChecks(d.ID, []protocol.Check{{ID: "c1", Type: protocol.TypeMotion}})
	if err != nil || d2.Rev != 2 || d2.Checks[0].Type != protocol.TypeMotion {
		t.Fatalf("%+v %v", d2, err)
	}
	if _, err := s.SetChecks(d.ID, []protocol.Check{{ID: "x", Type: "bogus"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad checks accepted: %v", err)
	}
	if _, err := s.SetChecks(d.ID, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty checks accepted: %v", err)
	}
	if _, err := s.SetChecks("nope", checks); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing device: %v", err)
	}
	if err := s.RevokeDevice(d.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.AuthDevice(d.ID, secret); ok {
		t.Error("revoked phone still authenticates")
	}
	if err := s.RevokeDevice(d.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke twice: %v", err)
	}
}

func TestTokens(t *testing.T) {
	s, _ := open(t)
	tk, secret, err := s.NewToken("home assistant")
	if err != nil || !strings.HasPrefix(secret, "cht_") || tk.Hash != "" {
		t.Fatalf("%+v %q %v", tk, secret, err)
	}
	if !s.AuthToken(secret) {
		t.Error("valid token refused")
	}
	for _, bad := range []string{"", "cht_", "cht_wrong", strings.TrimPrefix(secret, "cht_"), secret + "x"} {
		if s.AuthToken(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, _, err := s.NewToken("  "); !errors.Is(err, ErrInvalid) {
		t.Errorf("blank name: %v", err)
	}
	if err := s.DeleteToken(tk.ID); err != nil || s.AuthToken(secret) {
		t.Errorf("deleted token still works: %v", err)
	}
}

func TestPersistenceAndNoPlaintextSecrets(t *testing.T) {
	s, dir := open(t)
	u, _ := s.CreateUser("owner1", Owner, pw)
	cookie, _ := s.NewSession(u.ID)
	inv, _, _ := s.NewInvite(KindDevice, "porch", "", nil, u.ID)
	inv2, _, _ := s.NewInvite(KindUser, "", Viewer, nil, u.ID)
	_, apiSecret, _ := s.NewToken("t1")
	tok3, _, _ := s.NewInvite(KindDevice, "hall", "", nil, u.ID)
	d, devSecret, _ := s.Enroll(tok3)

	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{"password": pw, "cookie": cookie, "invite": inv, "user invite": inv2, "api token": apiSecret, "device secret": devSecret} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("state.json holds the %s in clear", name)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "state.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir mode %v", fi.Mode().Perm())
	}

	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Authenticate("owner1", pw); err != nil {
		t.Errorf("login after reload: %v", err)
	}
	if _, ok := s2.UserForSession(cookie); !ok {
		t.Error("session lost on restart")
	}
	if _, ok := s2.AuthDevice(d.ID, devSecret); !ok {
		t.Error("device lost on restart")
	}
	if !s2.AuthToken(apiSecret) {
		t.Error("token lost on restart")
	}
	if _, _, err := s2.Enroll(inv); err != nil {
		t.Errorf("pending invite lost on restart: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("damaged state opened")
	}
}

func TestPasswordHashChecks(t *testing.T) {
	h, err := hashPassword(pw)
	if err != nil || !verifyPassword(pw, h) || verifyPassword(pw+"x", h) {
		t.Fatalf("hash/verify: %v", err)
	}
	h2, _ := hashPassword(pw)
	if h == h2 {
		t.Error("same salt twice")
	}
	for _, bad := range []string{"", "x", "argon2id$m=1,t=1,p=1$$", "argon2id$m=99999999,t=2,p=1$AAAA$AAAA", "argon2id$m=65536,t=99,p=1$AAAA$AAAA", "bcrypt$a$b$c"} {
		if verifyPassword(pw, bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestNamesFoldOnlyASCII(t *testing.T) {
	s, _ := open(t)
	if _, err := s.CreateUser("sam", Owner, pw); err != nil {
		t.Fatal(err)
	}
	for _, look := range []string{"\u017fam", "SAM", "sAm"} { // long s folds to s under Unicode rules
		_, err := s.Authenticate(look, pw)
		if look == "\u017fam" && err == nil {
			t.Errorf("%q logged in as sam", look)
		}
		if look != "\u017fam" && err != nil {
			t.Errorf("%q should log in as sam: %v", look, err)
		}
	}
	if ValidUserName("\u017fam") || !ValidUserName("sam") {
		t.Error("ValidUserName")
	}
}

func TestSessionCapAndSweep(t *testing.T) {
	s, _ := open(t)
	now := clock(s, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	u, _ := s.CreateUser("owner1", Owner, pw)
	var first string
	for i := 0; i < MaxSessions+5; i++ {
		c, _ := s.NewSession(u.ID)
		if i == 0 {
			first = c
		}
		*now = now.Add(time.Second)
	}
	n := 0
	for _, ss := range s.d.Sessions {
		if ss.UserID == u.ID {
			n++
		}
	}
	if n != MaxSessions {
		t.Errorf("%d sessions kept, want %d", n, MaxSessions)
	}
	if _, ok := s.UserForSession(first); ok {
		t.Error("the oldest session survived the cap")
	}
	*now = now.Add(SessionMax + time.Hour)
	s.Sweep()
	if len(s.d.Sessions) != 0 {
		t.Errorf("sweep left %d sessions", len(s.d.Sessions))
	}
}
