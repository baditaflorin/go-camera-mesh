// Package store keeps everything `camhub serve` remembers: people, sessions, phones, one-time
// invites and API tokens. Secrets are never stored, only their hashes (SHA-256 for the random
// 256-bit values, argon2id for passwords). The whole state is one JSON file written atomically.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

type Role string

const (
	Owner  Role = "owner"
	Viewer Role = "viewer"
)

// Invite kinds.
const (
	KindSetup  = "setup"  // the first owner
	KindUser   = "user"   // a person added by the owner
	KindDevice = "device" // a phone
)

// Lifetimes and limits.
const (
	SetupTTL        = 30 * time.Minute
	UserInviteTTL   = 24 * time.Hour
	DeviceInviteTTL = 15 * time.Minute
	SessionIdle     = 12 * time.Hour
	SessionMax      = 7 * 24 * time.Hour
	MaxDevices      = 100
	MaxUsers        = 50
	MaxTokens       = 50
	MaxInvites      = 200
	MinPassword     = 12
	MaxPassword     = 128
)

// MaxSessions is how many logins one person keeps; the oldest are dropped.
const MaxSessions = 10

var (
	ErrNotFound  = errors.New("not found")
	ErrExists    = errors.New("already exists")
	ErrInvalid   = errors.New("invalid")
	ErrLimit     = errors.New("limit reached")
	ErrBadLogin  = errors.New("wrong name or password")
	ErrLastOwner = errors.New("cannot remove or disable the last owner")
	userNameRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{3,32}$`)
)

type User struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Role     Role      `json:"role"`
	PassHash string    `json:"pass_hash"`
	Created  time.Time `json:"created"`
	Disabled bool      `json:"disabled,omitempty"`
}

type session struct {
	UserID   string    `json:"user_id"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used"`
}

// Device is a registered phone.
type Device struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	SecretHash string           `json:"secret_hash"`
	Checks     []protocol.Check `json:"checks,omitempty"`
	Rev        int              `json:"rev"`
	Created    time.Time        `json:"created"`
	CreatedBy  string           `json:"created_by,omitempty"`
	Watched    bool             `json:"watched,omitempty"`     // it has watched at least once: going quiet is worth an alert
	MutedUntil int64            `json:"muted_until,omitempty"` // ms; no alerts about this camera before then
	// Areas are the zones, lines and lights checks drawn on the phone.
	Areas []protocol.Check `json:"areas,omitempty"`
	// Strict counts, per thing, how often the owner said "that was wrong".
	Strict map[string]int `json:"strict,omitempty"`
	// Sent is what the phone was last told to run: Checks, what the rules need, and Areas, tightened by Strict.
	Sent   []protocol.Check `json:"sent,omitempty"`
	Photos bool             `json:"photos,omitempty"` // a rule takes photos with this camera: its phone says so
}

type invite struct {
	Kind      string           `json:"kind"`
	DeviceID  string           `json:"device_id,omitempty"` // a new link for a camera that exists
	Name      string           `json:"name,omitempty"`
	Role      Role             `json:"role,omitempty"`
	Checks    []protocol.Check `json:"checks,omitempty"`
	Expires   time.Time        `json:"expires"`
	CreatedBy string           `json:"created_by,omitempty"`
}

// Token is a read-only API token.
type Token struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Hash     string    `json:"hash"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used,omitempty"`
}

type data struct {
	Users    map[string]*User    `json:"users"`
	Sessions map[string]*session `json:"sessions"` // key: hash of the cookie value
	Devices  map[string]*Device  `json:"devices"`
	Invites  map[string]*invite  `json:"invites"`          // key: hash of the token
	Tokens   map[string]*Token   `json:"tokens"`           // key: id
	Pushes   map[string]*Push    `json:"pushes,omitempty"` // key: hash of the address
	PushKey  string              `json:"push_key,omitempty"`
	Rules    map[string]*Rule    `json:"rules,omitempty"`
	Actions  map[string]*Action  `json:"actions,omitempty"`
	Settings Settings            `json:"settings"`
}

type Store struct {
	mu    sync.Mutex
	path  string
	d     data
	dummy string // a password hash to spend time on when the user does not exist
	now   func() time.Time
}

// Open loads (or creates) the store in dir, which is created with mode 0700.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	s := &Store{path: filepath.Join(dir, "state.json"), now: time.Now}
	if b, err := os.ReadFile(s.path); err == nil {
		if err := json.Unmarshal(b, &s.d); err != nil {
			return nil, fmt.Errorf("%s is damaged: %w", s.path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	s.d.Users = orEmpty(s.d.Users)
	s.d.Sessions = orEmpty(s.d.Sessions)
	s.d.Devices = orEmpty(s.d.Devices)
	s.d.Invites = orEmpty(s.d.Invites)
	s.d.Tokens = orEmpty(s.d.Tokens)
	s.d.Pushes = orEmpty(s.d.Pushes)
	s.d.Rules = orEmpty(s.d.Rules)
	s.d.Actions = orEmpty(s.d.Actions)
	var err error
	if s.dummy, err = hashPassword("dummy password for timing"); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	return s, s.saveLocked()
}

func orEmpty[T any](m map[string]T) map[string]T {
	if m == nil {
		return map[string]T{}
	}
	return m
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(&s.d, "", " ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// ---- secrets ----

// NewSecret returns 256 random bits as base64url.
func NewSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system has no randomness: nothing safe is possible
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Hash is the stored form of a random secret.
func Hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// sameName compares account and phone names the way they are stored: names are ASCII, so only ASCII
// letters fold (Unicode folding would let "ſam" log in as "sam" under a different throttle key).
func sameName(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func sameHash(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// ---- users ----

// ValidUserName reports whether name can be an account name.
func ValidUserName(name string) bool { return userNameRe.MatchString(name) }

func ValidPassword(p string) error {
	n := len([]rune(p))
	if n < MinPassword || n > MaxPassword {
		return fmt.Errorf("%w: password must be %d to %d characters", ErrInvalid, MinPassword, MaxPassword)
	}
	return nil
}

func (s *Store) HasUsers() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.d.Users) > 0
}

func (s *Store) CreateUser(name string, role Role, password string) (*User, error) {
	if !userNameRe.MatchString(name) {
		return nil, fmt.Errorf("%w: a name is 3 to 32 letters, digits, '.', '_' or '-'", ErrInvalid)
	}
	if role != Owner && role != Viewer {
		return nil, fmt.Errorf("%w: role", ErrInvalid)
	}
	if err := ValidPassword(password); err != nil {
		return nil, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.d.Users) >= MaxUsers {
		return nil, ErrLimit
	}
	for _, u := range s.d.Users {
		if sameName(u.Name, name) {
			return nil, ErrExists
		}
	}
	u := &User{ID: newID(), Name: name, Role: role, PassHash: hash, Created: s.now().UTC()}
	s.d.Users[u.ID] = u
	return u, s.saveLocked()
}

// Authenticate checks a name and password. It spends the same time whether or not the user exists.
func (s *Store) Authenticate(name, password string) (*User, error) {
	s.mu.Lock()
	var found *User
	for _, u := range s.d.Users {
		if sameName(u.Name, name) {
			c := *u
			found = &c
			break
		}
	}
	dummy := s.dummy
	s.mu.Unlock()
	if found == nil {
		verifyPassword(password, dummy)
		return nil, ErrBadLogin
	}
	if !verifyPassword(password, found.PassHash) || found.Disabled {
		return nil, ErrBadLogin
	}
	return found, nil
}

func (s *Store) Users() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]User, 0, len(s.d.Users))
	for _, u := range s.d.Users {
		c := *u
		c.PassHash = ""
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

func (s *Store) owners(except string) int {
	n := 0
	for id, u := range s.d.Users {
		if id != except && u.Role == Owner && !u.Disabled {
			n++
		}
	}
	return n
}

// SetDisabled turns a person off or on; their sessions end when they are turned off.
func (s *Store) SetDisabled(id string, disabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.d.Users[id]
	if !ok {
		return ErrNotFound
	}
	if disabled && u.Role == Owner && s.owners(id) == 0 {
		return ErrLastOwner
	}
	u.Disabled = disabled
	if disabled {
		s.endSessionsLocked(id)
	}
	return s.saveLocked()
}

func (s *Store) DeleteUser(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.d.Users[id]
	if !ok {
		return ErrNotFound
	}
	if u.Role == Owner && s.owners(id) == 0 {
		return ErrLastOwner
	}
	delete(s.d.Users, id)
	s.endSessionsLocked(id)
	for k, p := range s.d.Pushes {
		if p.UserID == id {
			delete(s.d.Pushes, k)
		}
	}
	return s.saveLocked()
}

// ---- sessions ----

func (s *Store) endSessionsLocked(userID string) {
	for h, ss := range s.d.Sessions {
		if ss.UserID == userID {
			delete(s.d.Sessions, h)
		}
	}
}

// NewSession returns the cookie value for a login.
func (s *Store) NewSession(userID string) (string, error) {
	secret := NewSecret()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	s.d.Sessions[Hash(secret)] = &session{UserID: userID, Created: now, LastUsed: now}
	// a person keeps at most MaxSessions logins; the oldest ones are dropped
	var mine []string
	for h, ss := range s.d.Sessions {
		if ss.UserID == userID {
			mine = append(mine, h)
		}
	}
	if len(mine) > MaxSessions {
		sort.Slice(mine, func(i, j int) bool { return s.d.Sessions[mine[i]].LastUsed.Before(s.d.Sessions[mine[j]].LastUsed) })
		for _, h := range mine[:len(mine)-MaxSessions] {
			delete(s.d.Sessions, h)
		}
	}
	return secret, s.saveLocked()
}

// UserForSession returns the person behind a cookie value, if it is valid.
func (s *Store) UserForSession(secret string) (*User, bool) {
	if secret == "" {
		return nil, false
	}
	h := Hash(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.d.Sessions[h]
	if !ok {
		return nil, false
	}
	now := s.now()
	if now.Sub(ss.LastUsed) > SessionIdle || now.Sub(ss.Created) > SessionMax {
		delete(s.d.Sessions, h)
		_ = s.saveLocked()
		return nil, false
	}
	u, ok := s.d.Users[ss.UserID]
	if !ok || u.Disabled {
		return nil, false
	}
	ss.LastUsed = now.UTC() // kept in memory; saved with the next change
	c := *u
	c.PassHash = ""
	return &c, true
}

func (s *Store) EndSession(secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.d.Sessions, Hash(secret))
	_ = s.saveLocked()
}

// ---- invites ----

func (s *Store) sweepLocked() {
	now := s.now()
	for h, iv := range s.d.Invites {
		if now.After(iv.Expires) {
			delete(s.d.Invites, h)
		}
	}
	for h, ss := range s.d.Sessions {
		if now.Sub(ss.LastUsed) > SessionIdle || now.Sub(ss.Created) > SessionMax {
			delete(s.d.Sessions, h)
		}
	}
}

// Sweep forgets expired invites and sessions (call it now and then).
func (s *Store) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := len(s.d.Invites) + len(s.d.Sessions)
	s.sweepLocked()
	if len(s.d.Invites)+len(s.d.Sessions) != before {
		_ = s.saveLocked()
	}
}

// NewInvite makes a one-time token. A setup invite replaces any earlier one.
func (s *Store) NewInvite(kind, name string, role Role, checks []protocol.Check, createdBy string) (string, time.Time, error) {
	var ttl time.Duration
	switch kind {
	case KindSetup:
		ttl = SetupTTL
	case KindUser:
		ttl = UserInviteTTL
		if role != Owner && role != Viewer {
			return "", time.Time{}, fmt.Errorf("%w: role", ErrInvalid)
		}
	case KindDevice:
		ttl = DeviceInviteTTL
		if !protocol.ValidName(name) {
			return "", time.Time{}, fmt.Errorf("%w: a phone name is 1 to 32 letters, digits, space, '-' or '_'", ErrInvalid)
		}
		if err := protocol.ValidateChecks(checks); err != nil {
			return "", time.Time{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	default:
		return "", time.Time{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	if kind == KindSetup {
		for h, iv := range s.d.Invites {
			if iv.Kind == KindSetup {
				delete(s.d.Invites, h)
			}
		}
	}
	if len(s.d.Invites) >= MaxInvites {
		return "", time.Time{}, ErrLimit
	}
	secret := NewSecret()
	exp := s.now().Add(ttl).UTC()
	s.d.Invites[Hash(secret)] = &invite{Kind: kind, Name: name, Role: role, Checks: checks, Expires: exp, CreatedBy: createdBy}
	return secret, exp, s.saveLocked()
}

// peekLocked reports whether token is a valid, unexpired invite of the kind, without using it up.
func (s *Store) peekLocked(token, kind string) bool {
	iv, ok := s.d.Invites[Hash(token)]
	return ok && iv.Kind == kind && !s.now().After(iv.Expires)
}

// consumeLocked removes and returns a valid invite of the kind.
func (s *Store) consumeLocked(token, kind string) (*invite, bool) {
	h := Hash(token)
	iv, ok := s.d.Invites[h]
	if !ok || iv.Kind != kind {
		return nil, false
	}
	delete(s.d.Invites, h) // used or not, a token that was presented once is spent
	if s.now().After(iv.Expires) {
		return nil, false
	}
	return iv, true
}

// Join turns a setup or user invite into an account. A setup invite only works while there are no users.
func (s *Store) Join(token, kind, name, password string) (*User, error) {
	if kind != KindSetup && kind != KindUser {
		return nil, ErrInvalid
	}
	if !userNameRe.MatchString(name) {
		return nil, fmt.Errorf("%w: a name is 3 to 32 letters, digits, '.', '_' or '-'", ErrInvalid)
	}
	if err := ValidPassword(password); err != nil {
		return nil, err
	}
	// refuse a bad token before spending 64 MiB and 100 ms on a password hash
	s.mu.Lock()
	ok := s.peekLocked(token, kind) && (kind != KindSetup || len(s.d.Users) == 0)
	s.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	hash, err := hashPassword(password) // slow: done before taking the lock
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == KindSetup && len(s.d.Users) > 0 {
		return nil, ErrNotFound
	}
	if !s.peekLocked(token, kind) {
		return nil, ErrNotFound
	}
	// a taken name or a full house must not spend the invite
	for _, u := range s.d.Users {
		if sameName(u.Name, name) {
			return nil, ErrExists
		}
	}
	if len(s.d.Users) >= MaxUsers {
		return nil, ErrLimit
	}
	iv, _ := s.consumeLocked(token, kind)
	role := iv.Role
	if kind == KindSetup {
		role = Owner
	}
	u := &User{ID: newID(), Name: name, Role: role, PassHash: hash, Created: s.now().UTC()}
	s.d.Users[u.ID] = u
	return u, s.saveLocked()
}

// ---- devices ----

// Enroll spends a phone invite and registers the phone. The secret is returned once.
func (s *Store) Enroll(token string) (*Device, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.peekLocked(token, KindDevice) {
		return nil, "", ErrNotFound
	}
	if s.d.Invites[Hash(token)].DeviceID != "" {
		return s.relinkLocked(token)
	}
	if len(s.d.Devices) >= MaxDevices {
		return nil, "", ErrLimit
	}
	// a name that is already taken must not spend the invite
	for _, d := range s.d.Devices {
		if sameName(d.Name, s.d.Invites[Hash(token)].Name) {
			return nil, "", ErrExists
		}
	}
	iv, _ := s.consumeLocked(token, KindDevice)
	secret := NewSecret()
	d := &Device{ID: newID(), Name: iv.Name, SecretHash: Hash(secret), Checks: iv.Checks, Rev: 1, Created: s.now().UTC(), CreatedBy: iv.CreatedBy}
	s.d.Devices[d.ID] = d
	return cloneDevice(d), secret, s.saveLocked()
}

// relinkLocked gives an existing camera a new secret: the phone holding the old one stops working.
func (s *Store) relinkLocked(token string) (*Device, string, error) {
	iv, _ := s.consumeLocked(token, KindDevice)
	d, ok := s.d.Devices[iv.DeviceID]
	if !ok { // removed since the link was made
		return nil, "", ErrNotFound
	}
	secret := NewSecret()
	// Watched starts over: the new phone is being set up, not lost.
	d.SecretHash, d.Watched = Hash(secret), false
	return cloneDevice(d), secret, s.saveLocked()
}

// NewRelink makes a one-time link that moves an existing camera to a phone (a new one, or the same one again).
func (s *Store) NewRelink(id, createdBy string) (string, time.Time, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	d, ok := s.d.Devices[id]
	if !ok {
		return "", time.Time{}, "", ErrNotFound
	}
	for h, iv := range s.d.Invites { // only the newest link for a camera works
		if iv.DeviceID == id {
			delete(s.d.Invites, h)
		}
	}
	if len(s.d.Invites) >= MaxInvites {
		return "", time.Time{}, "", ErrLimit
	}
	secret := NewSecret()
	exp := s.now().Add(DeviceInviteTTL).UTC()
	s.d.Invites[Hash(secret)] = &invite{Kind: KindDevice, DeviceID: id, Name: d.Name, Expires: exp, CreatedBy: createdBy}
	return secret, exp, d.Name, s.saveLocked()
}

// RenameDevice gives a camera a new name; no two cameras share one.
func (s *Store) RenameDevice(id, name string) (*Device, error) {
	if !protocol.ValidName(name) {
		return nil, fmt.Errorf("%w: a camera name is 1 to 32 letters, digits, space, '-' or '_'", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, ErrNotFound
	}
	for _, o := range s.d.Devices {
		if o.ID != id && sameName(o.Name, name) {
			return nil, ErrExists
		}
	}
	d.Name = name
	return cloneDevice(d), s.saveLocked()
}

// MuteDevice stops alerts about a camera until the given time (ms); 0 starts them again.
func (s *Store) MuteDevice(id string, until int64) (*Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, ErrNotFound
	}
	d.MutedUntil = until
	return cloneDevice(d), s.saveLocked()
}

func sameChecks(a, b []protocol.Check) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func cloneDevice(d *Device) *Device {
	c := *d
	c.SecretHash = ""
	return &c
}

// AuthDevice checks a phone's id and secret.
func (s *Store) AuthDevice(id, secret string) (*Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	want := Hash(secret)
	if !ok {
		sameHash(want, want) // keep the time alike
		return nil, false
	}
	if !sameHash(d.SecretHash, want) {
		return nil, false
	}
	return cloneDevice(d), true
}

func (s *Store) Device(id string) (*Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, false
	}
	return cloneDevice(d), true
}

func (s *Store) Devices() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Device, 0, len(s.d.Devices))
	for _, d := range s.d.Devices {
		out = append(out, *cloneDevice(d))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// SetChecks replaces a phone's checks and bumps its revision.
func (s *Store) SetChecks(id string, checks []protocol.Check) (*Device, error) {
	if len(checks) == 0 {
		return nil, fmt.Errorf("%w: a phone needs at least one check", ErrInvalid)
	}
	if err := protocol.ValidateChecks(checks); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return nil, ErrNotFound
	}
	d.Checks, d.Rev = checks, d.Rev+1
	return cloneDevice(d), s.saveLocked()
}

// MarkWatched remembers that a phone has watched at least once.
func (s *Store) MarkWatched(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.d.Devices[id]
	if !ok {
		return ErrNotFound
	}
	if d.Watched {
		return nil
	}
	d.Watched = true
	return s.saveLocked()
}

// RevokeDevice removes a phone; its secret stops working at once.
func (s *Store) RevokeDevice(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Devices[id]; !ok {
		return ErrNotFound
	}
	delete(s.d.Devices, id)
	for rid, r := range s.d.Rules { // rules about this camera only go with it
		if r.CameraID == id {
			delete(s.d.Rules, rid)
		}
	}
	return s.saveLocked()
}

// ---- API tokens ----

// NewToken makes a read-only token; the secret ("cht_...") is returned once.
func (s *Store) NewToken(name string) (*Token, string, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 40 || strings.ContainsAny(name, "\x00\r\n") {
		return nil, "", fmt.Errorf("%w: a token needs a name of 1 to 40 characters", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.d.Tokens) >= MaxTokens {
		return nil, "", ErrLimit
	}
	secret := "cht_" + NewSecret()
	t := &Token{ID: newID(), Name: name, Hash: Hash(secret), Created: s.now().UTC()}
	s.d.Tokens[t.ID] = t
	c := *t
	c.Hash = ""
	return &c, secret, s.saveLocked()
}

// AuthToken reports whether secret is a valid API token.
func (s *Store) AuthToken(secret string) bool {
	if !strings.HasPrefix(secret, "cht_") {
		return false
	}
	want := Hash(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.d.Tokens {
		if sameHash(t.Hash, want) {
			t.LastUsed = s.now().UTC()
			return true
		}
	}
	return false
}

func (s *Store) Tokens() []Token {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Token, 0, len(s.d.Tokens))
	for _, t := range s.d.Tokens {
		c := *t
		c.Hash = ""
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

func (s *Store) DeleteToken(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Tokens[id]; !ok {
		return ErrNotFound
	}
	delete(s.d.Tokens, id)
	return s.saveLocked()
}
