package ui

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const privilegesFresh = 5 * time.Second

type userPrivileges struct {
	all map[string]pve.Privileges
	err error

	mu    sync.Mutex
	asked map[string]*askedPath
}

type askedPath struct {
	once  sync.Once
	privs pve.Privileges
	err   error
}

func (s *Server) userPrivileges(ctx context.Context, u user) (*userPrivileges, error) {
	up, err := s.privileges.get(ctx, u.ticket.Username, privilegesFresh, s.now, func(ctx context.Context) *userPrivileges {
		all, err := s.Accounts.AllPrivileges(ctx, u.ticket)
		return &userPrivileges{all: all, err: err, asked: map[string]*askedPath{}}
	})
	if err != nil {
		return nil, err
	}
	if up.err != nil {
		s.privileges.forget(u.ticket.Username, func(kept *userPrivileges) bool { return kept == up })
		return nil, fmt.Errorf("reading the user's privileges: %w", up.err)
	}
	return up, nil
}

func (s *Server) privilegesOn(ctx context.Context, u user, paths []string) ([]pve.Privileges, error) {
	up, err := s.userPrivileges(ctx, u)
	if err != nil {
		return nil, err
	}
	privs := make([]pve.Privileges, len(paths))
	errs := make([]error, len(paths))
	sem := make(chan struct{}, privilegeAsks)
	var wg sync.WaitGroup
	for i, path := range paths {
		if listed, ok := up.all[path]; ok || !inheritedHere(up.all, path) {
			privs[i] = listed
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			privs[i], errs[i] = s.askedPrivileges(ctx, u, up, path)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return privs, nil
}

func (s *Server) askedPrivileges(ctx context.Context, u user, up *userPrivileges, path string) (pve.Privileges, error) {
	up.mu.Lock()
	a, ok := up.asked[path]
	if !ok {
		a = &askedPath{}
		up.asked[path] = a
	}
	up.mu.Unlock()
	a.once.Do(func() { a.privs, a.err = s.Accounts.Privileges(ctx, u.ticket, path) })
	if a.err != nil {
		up.mu.Lock()
		if up.asked[path] == a {
			delete(up.asked, path)
		}
		up.mu.Unlock()
	}
	return a.privs, a.err
}
