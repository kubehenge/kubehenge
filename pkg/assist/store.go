package assist

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/seal"
)

const (
	counterTimeout = 10 * time.Second
	// retryPause keeps a dead disk or management cluster from being tried by every call.
	retryPause = 30 * time.Second
	markBytes  = 4
)

// grantsSealing binds the sealed file to its use, so that no other sealed value opens as it.
var grantsSealing = []byte("kubehenge assistant grants")

// ErrCounter says that the change is on disk but its counter was not kept elsewhere. A change that
// was not written never answers it.
var ErrCounter = errors.New("the grants' counter was not kept")

// ErrUnchecked keeps a stored change from running while a restored file could not be told from a
// current one, so that none runs twice.
var ErrUnchecked = errors.New("the change waits until the management cluster answers")

// Counter keeps the sealed file's counter somewhere a restore of the appliance does not reach.
type Counter interface {
	// Kept is the counter last kept, zero when none was.
	Kept(ctx context.Context) (uint64, error)
	// Keep never lowers the counter: it refuses an n below the value it reads, in one write with
	// that read.
	Keep(ctx context.Context, n uint64) error
}

// Lost says when and why the grants could not be read.
type Lost struct {
	At  time.Time `json:"at"`
	Why string    `json:"why"`
}

type contents struct {
	Counter uint64    `json:"counter"`
	Lost    *Lost     `json:"lost,omitempty"`
	Grants  []*record `json:"grants"`
	// Requests are the changes assistants asked for.
	Requests []*Request `json:"requests,omitempty"`
	// Unchecked is the counter of a file not yet held against the kept one.
	Unchecked *uint64 `json:"unchecked,omitempty"`
	// Restored are the people still to be told that the grants came from a backup.
	Restored []string `json:"restored,omitempty"`
}

// Store holds the grants in one sealed file.
type Store struct {
	file    string
	keyFile string
	counter Counter
	now     func() time.Time

	mu    sync.Mutex
	state *contents
	key   []byte
	// unsaved is set while the file lacks an ending or a lowering that memory holds.
	unsaved   bool
	uncounted bool
	failed    time.Time
	changed   chan struct{}
	began     map[string]time.Time
	restarted []string
	proofs    proofIndex
}

// NewStore keeps the grants and their key in dir, so that a backup of the appliance holds both. It
// reads them on first use, and again on the next one while that fails.
func NewStore(dir string, counter Counter) (*Store, error) {
	if dir == "" || counter == nil {
		return nil, errors.New("assistants need the appliance and a counter")
	}
	return &Store{
		file:    filepath.Join(dir, "assistants.sealed"),
		keyFile: filepath.Join(dir, "assistants.key"),
		counter: counter,
		now:     time.Now,
	}, nil
}

// SetClock replaces the system's clock.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// SeeRestored says, once for each person, that the grants came from a backup.
func (s *Store) SeeRestored(ctx context.Context, person string) (bool, error) {
	restored := false
	err := s.use(ctx, func(c *contents) bool {
		i := slices.Index(c.Restored, person)
		if i < 0 {
			return false
		}
		c.Restored, restored = slices.Delete(c.Restored, i, i+1), true
		return true
	})
	return restored, err
}

// Mark tells the Proxmox VE tokens of this store's grants from those of another appliance.
func (s *Store) Mark(ctx context.Context) (string, error) {
	var mark string
	err := s.read(ctx, func(*contents) { mark = hex.EncodeToString(hashOf(string(s.key))[:markBytes]) })
	return mark, err
}

// Lost is the last time the grants could not be read, nil when never or once a new grant was made.
func (s *Store) Lost(ctx context.Context) (*Lost, error) {
	var lost *Lost
	err := s.read(ctx, func(c *contents) {
		if c.Lost != nil {
			l := *c.Lost
			lost = &l
		}
	})
	return lost, err
}

func (s *Store) read(ctx context.Context, f func(*contents)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(ctx); err != nil {
		return err
	}
	f(s.state)
	return nil
}

// use is read for a note of last use, which is written without raising the counter. A failed write
// loses only the note.
func (s *Store) use(ctx context.Context, f func(*contents) (noted bool)) error {
	return s.read(ctx, func(c *contents) {
		if f(c) {
			_ = s.write(c)
		}
	})
}

// effect is what an edit does to what the grants allow.
type effect int

const (
	unchanged effect = iota
	widens
	// narrows holds in memory even when it cannot be written.
	narrows
)

// change edits a copy of the grants and saves it.
func (s *Store) change(ctx context.Context, edit func(*contents) (effect, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(ctx); err != nil {
		return err
	}
	raw, err := json.Marshal(s.state)
	if err != nil {
		return fmt.Errorf("copying the grants: %w", err)
	}
	var next contents
	if err = json.Unmarshal(raw, &next); err != nil {
		return fmt.Errorf("copying the grants: %w", err)
	}
	did, err := edit(&next)
	if err != nil || did == unchanged && !s.unsaved {
		return err
	}
	if next.Unchecked != nil && s.state.runsStored(&next) {
		return ErrUnchecked
	}
	next.Counter++
	if err := s.write(&next); err != nil {
		s.failed = s.now()
		if did == narrows {
			s.state, s.unsaved = &next, true
			s.wake()
		}
		return err
	}
	s.state, s.unsaved = &next, false
	s.wake()
	return s.keep(ctx)
}

// load reads the grants once. Each call also drops the grants past their end date and tries again
// what a failed write left out.
func (s *Store) load(ctx context.Context) error {
	if s.state == nil {
		if err := s.readAndCheck(ctx); err != nil {
			return err
		}
	}
	s.expire()
	s.retry(ctx)
	return nil
}

// Resumes says whether an approval holds over a restart. The assistant's person approved it, so
// their token carries it on, and it needs no secret or browser sign-in.
func (r *Request) Resumes() bool {
	return r.By != "" && r.By == r.Person && len(r.Secrets) == 0 && r.Action != ActionChangeAccess
}

// runsStored says whether next starts a change that was stored as waiting.
func (c *contents) runsStored(next *contents) bool {
	return slices.ContainsFunc(next.Requests, func(r *Request) bool {
		before := c.request(r.ID)
		return r.State == Acting && before != nil && before.State != Acting
	})
}

func (s *Store) kept(ctx context.Context) (uint64, error) {
	bounded, cancel := context.WithTimeout(ctx, counterTimeout)
	defer cancel()
	n, err := s.counter.Kept(bounded)
	if err != nil {
		return 0, fmt.Errorf("reading the grants' counter: %w", err)
	}
	return n, nil
}

// readAndCheck reads the file and holds it against the counter. An unread counter stops no grant.
func (s *Store) readAndCheck(ctx context.Context) error {
	kept, unread := s.kept(ctx)
	c, why, err := s.fromDisk(kept)
	if err != nil {
		return err
	}
	if why != "" {
		c = &contents{Counter: max(kept, c.Counter) + 1, Lost: &Lost{At: s.now(), Why: why}}
		if err := s.write(c); err != nil {
			return err
		}
	} else if c.Unchecked == nil {
		disk := c.Counter
		c.Unchecked = &disk
	}
	s.state = c
	// What was acting when the process ended may or may not have happened, so it is never repeated.
	for _, r := range c.Requests {
		switch r.State {
		case Acting:
			r.end(Unknown, cutOff, s.now())
		case Delayed:
			// One that was to run at once only waits for its backup.
			if !r.Loses {
				continue
			}
			r.RunsAt = s.now().Add(LossDelay)
			if s.began == nil {
				s.began = map[string]time.Time{}
			}
			s.began[r.ID] = s.now()
			s.restarted = append(s.restarted, r.ID)
		case Waiting:
			if r.By == "" || r.Resumes() {
				continue
			}
			r.By, r.Note, r.Held = "", "", "the interface restarted: approve again"
		case Done, Failed, Refused, Withdrawn, Cancelled, Outdated, Unknown:
			continue
		}
		s.unsaved = true
	}
	if unread != nil {
		s.unsaved, s.failed = true, s.now()
		return nil //nolint:nilerr // an unread counter stops no grant
	}
	s.check(kept)
	if c.Counter > kept {
		_ = s.keep(ctx) // retry tries it again
	}
	return nil
}

// check holds the file as read against the kept counter. The file is written before the counter, so
// one that is ahead is from a crash between the two, and one that is behind was restored.
func (s *Store) check(kept uint64) {
	c := s.state
	if c.Unchecked == nil {
		return
	}
	disk := *c.Unchecked
	c.Unchecked = nil
	if kept <= disk {
		return
	}
	now := s.now()
	// A change that waits in the older file may have run since.
	c.cancel(func(*Request) bool { return true }, "the appliance was restored", now)
	for _, r := range c.Grants {
		if !slices.Contains(c.Restored, r.Person) {
			c.Restored = append(c.Restored, r.Person)
		}
	}
	if len(c.Grants) == 0 && disk == 0 {
		c.Lost = &Lost{At: now, Why: "missing"}
	}
	c.Counter = max(c.Counter, kept) + 1
	s.unsaved = true
}

func (s *Store) expire() {
	now := s.now()
	s.state.Grants = slices.DeleteFunc(s.state.Grants, func(r *record) bool {
		if r.Ends.IsZero() || now.Before(r.Ends) {
			return false
		}
		s.unsaved = true
		s.state.cancel(func(q *Request) bool { return q.Grant == r.ID }, "the assistant's access ended", now)
		return true
	})
	s.state.Requests = slices.DeleteFunc(s.state.Requests, func(r *Request) bool {
		old := !r.Open() && now.Sub(r.Finished) >= keptFor
		s.unsaved = s.unsaved || old
		return old
	})
	s.trim(now)
	maps.DeleteFunc(s.began, func(id string, _ time.Time) bool { return s.state.request(id) == nil })
}

func (s *Store) trim(now time.Time) {
	newest := slices.SortedStableFunc(slices.Values(s.state.Requests), func(a, b *Request) int { return b.Finished.Compare(a.Finished) })
	kept, over := map[string]int{}, map[*Request]bool{}
	for _, r := range newest {
		if r.Open() || r.State == Refused && now.Sub(r.Finished) < refusedFor {
			continue
		}
		kept[r.Grant]++
		over[r] = kept[r.Grant] > keptFinished
	}
	s.state.Requests = slices.DeleteFunc(s.state.Requests, func(r *Request) bool { return over[r] })
}

func (s *Store) retry(ctx context.Context) {
	if !s.unsaved && !s.uncounted && s.state.Unchecked == nil {
		return
	}
	if since := s.now().Sub(s.failed); since >= 0 && since < retryPause {
		return
	}
	if s.state.Unchecked != nil {
		kept, err := s.kept(ctx)
		if err != nil {
			s.failed = s.now()
			return
		}
		s.check(kept)
		s.unsaved = true
	}
	if s.unsaved {
		if err := s.write(s.state); err != nil {
			s.failed = s.now()
			return
		}
		s.unsaved = false
	}
	_ = s.keep(ctx) // tried again after the pause
}

// fromDisk reads the key, made anew when there is none, and the grants. why says what makes them
// lost.
func (s *Store) fromDisk(kept uint64) (*contents, string, error) {
	key, err := readIfThere(s.keyFile)
	if err != nil {
		return nil, "", err
	}
	sealed, err := readIfThere(s.file)
	if err != nil {
		return nil, "", err
	}
	c, why := &contents{}, ""
	switch {
	case sealed == nil && kept > 0:
		why = "missing"
	case sealed == nil:
	default:
		if opened, err := open(key, sealed); err != nil {
			why = "does not open"
		} else {
			c = opened
		}
	}
	if len(key) != seal.KeySize {
		key = make([]byte, seal.KeySize)
		_, _ = rand.Read(key) // crypto/rand.Read never fails
		if err := appliance.WriteFileAtomic(s.keyFile, key); err != nil {
			return nil, "", fmt.Errorf("keeping the grants' key: %w", err)
		}
	}
	s.key = key
	return c, why, nil
}

// readIfThere is nil for a file that does not exist.
func readIfThere(path string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the grants: %w", err)
	}
	return raw, nil
}

// keep outlives the request that made the change, whose file is already written.
func (s *Store) keep(ctx context.Context) error {
	if s.state.Unchecked != nil {
		s.uncounted = true
		return nil
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), counterTimeout)
	defer cancel()
	err := s.counter.Keep(bounded, s.state.Counter)
	s.uncounted = err != nil
	if err != nil {
		s.failed = s.now()
		return fmt.Errorf("%w: %w", ErrCounter, err)
	}
	return nil
}

func (s *Store) write(c *contents) error {
	plain, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encoding the grants: %w", err)
	}
	sealed, err := seal.Seal(s.key, plain, grantsSealing)
	if err != nil {
		return fmt.Errorf("sealing the grants: %w", err)
	}
	if err := appliance.WriteFileAtomic(s.file, sealed); err != nil {
		return fmt.Errorf("keeping the grants: %w", err)
	}
	return nil
}

func open(key, sealed []byte) (*contents, error) {
	plain, err := seal.Open(key, sealed, grantsSealing)
	if err != nil {
		return nil, fmt.Errorf("opening the grants: %w", err)
	}
	var c contents
	if err := json.Unmarshal(plain, &c); err != nil {
		return nil, fmt.Errorf("reading the grants: %w", err)
	}
	return &c, nil
}
