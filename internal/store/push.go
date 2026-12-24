package store

import (
	"fmt"
	"sort"
	"time"
)

// Push is one browser that wants to be told when a camera stops watching.
type Push struct {
	UserID   string    `json:"user_id"`
	Endpoint string    `json:"endpoint"`
	P256dh   string    `json:"p256dh"`
	Auth     string    `json:"auth"`
	Created  time.Time `json:"created"`
}

const (
	maxPushPerUser = 10
	maxPushTotal   = 50
)

// PushKey returns the server's push key, making one with generate on first use.
func (s *Store) PushKey(generate func() (string, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d.PushKey != "" {
		return s.d.PushKey, nil
	}
	k, err := generate()
	if err != nil {
		return "", err
	}
	s.d.PushKey = k
	return k, s.saveLocked()
}

// AddPush remembers a browser. The same address again replaces it (and moves it to this person).
// A person's oldest one makes room when they have too many.
func (s *Store) AddPush(p Push) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Users[p.UserID]; !ok {
		return ErrNotFound
	}
	key := Hash(p.Endpoint)
	if _, ok := s.d.Pushes[key]; !ok {
		var mine []string
		for k, x := range s.d.Pushes {
			if x.UserID == p.UserID {
				mine = append(mine, k)
			}
		}
		if len(mine) >= maxPushPerUser {
			sort.Slice(mine, func(i, j int) bool { return s.d.Pushes[mine[i]].Created.Before(s.d.Pushes[mine[j]].Created) })
			delete(s.d.Pushes, mine[0])
		}
		if len(s.d.Pushes) >= maxPushTotal {
			return fmt.Errorf("%w: too many devices get notifications already", ErrInvalid)
		}
	}
	p.Created = s.now()
	s.d.Pushes[key] = &p
	return s.saveLocked()
}

// UserPush returns this person's browser with that address.
func (s *Store) UserPush(userID, endpoint string) (Push, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.d.Pushes[Hash(endpoint)]; ok && p.UserID == userID {
		return *p, true
	}
	return Push{}, false
}

// RemovePush forgets a browser; userID "" means whoever it belongs to (the push service says it is gone).
func (s *Store) RemovePush(userID, endpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Hash(endpoint)
	p, ok := s.d.Pushes[key]
	if !ok || (userID != "" && p.UserID != userID) {
		return ErrNotFound
	}
	delete(s.d.Pushes, key)
	return s.saveLocked()
}

// Pushes lists the browsers to notify: those of people who may still log in.
func (s *Store) Pushes() []Push {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Push
	for _, p := range s.d.Pushes {
		if u, ok := s.d.Users[p.UserID]; ok && !u.Disabled {
			out = append(out, *p)
		}
	}
	return out
}
