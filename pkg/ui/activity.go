package ui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

const (
	activityFile                 = "activity.jsonl"
	activityKept                 = 90 * day
	activityMaxBytes             = 8 << 20
	activityInMemory             = 2000
	activityFileMode fs.FileMode = 0o600
	day                          = 24 * time.Hour
	scanStart                    = 64 << 10
	detailSettings               = "settings"
)

type activityEntry struct {
	At        time.Time         `json:"at"`
	User      string            `json:"user"`
	What      string            `json:"what"`
	Cluster   string            `json:"cluster,omitempty"`
	Assistant string            `json:"assistant,omitempty"`
	Failed    bool              `json:"failed,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
	Changes   []valueChange     `json:"changes,omitempty"`
	More      int               `json:"more,omitempty"`
	Named     string            `json:"named,omitempty"`
}

type changedValuesOf struct {
	line    string
	changes []valueChange
	more    int
}

type changedValuesKey struct{}

func withChangedValues(ctx context.Context, v changedValuesOf) context.Context {
	return context.WithValue(ctx, changedValuesKey{}, v)
}

type askedKey struct{}

func (e *activityEntry) askedBy(q *assist.Request) {
	delete(e.Details, "assistant")
	if q.Person == e.User {
		e.Assistant = q.Assistant
		return
	}
	if e.Details == nil {
		e.Details = map[string]string{}
	}
	e.Details["assistant"], e.Details["person"] = q.Assistant, q.Person
}

type changeMutex struct {
	sync.Mutex

	changed chan struct{}
}

func (m *changeMutex) Unlock() {
	m.signal()
	m.Mutex.Unlock()
}

func (m *changeMutex) wake() {
	m.Lock()
	m.signal()
	m.release()
}

func (m *changeMutex) signal() {
	if m.changed != nil {
		close(m.changed)
		m.changed = nil
	}
}

func (m *changeMutex) release() { m.Mutex.Unlock() }

func (m *changeMutex) next() <-chan struct{} {
	if m.changed == nil {
		m.changed = make(chan struct{})
	}
	return m.changed
}

type activityLog struct {
	mu       changeMutex
	path     string
	size     int64
	maxBytes int64
	mem      []activityEntry
}

func newActivityLog(dir, name string) *activityLog {
	l := &activityLog{maxBytes: activityMaxBytes}
	if dir == "" {
		return l
	}
	l.path = filepath.Join(dir, name)
	if fi, err := os.Stat(l.path); err == nil {
		l.size = fi.Size()
	}
	return l
}

func (l *activityLog) add(e *activityEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path == "" {
		l.mem = append(l.mem, *e)
		if over := len(l.mem) - activityInMemory; over > 0 {
			l.mem = slices.Delete(l.mem, 0, over)
		}
		return nil
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err //nolint:wrapcheck // an entry of strings and a time always encodes
	}
	line = append(line, '\n')
	if l.size+int64(len(line)) > l.maxBytes {
		if terr := l.trim(e.At); terr != nil {
			return terr
		}
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, activityFileMode)
	if err != nil {
		return err //nolint:wrapcheck // the logger reports it as the file's
	}
	n, werr := f.Write(line)
	l.size += int64(n)
	return errors.Join(werr, f.Close())
}

func (l *activityLog) trim(now time.Time) error {
	all, err := l.readFile()
	if err != nil {
		return err
	}
	all = all[len(all)/2:]
	all = slices.DeleteFunc(all, func(e activityEntry) bool { return now.Sub(e.At) > activityKept })
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for i := range all {
		if err := enc.Encode(&all[i]); err != nil {
			return err //nolint:wrapcheck // as in add
		}
	}
	tmp := l.path + ".new"
	if err := os.WriteFile(tmp, b.Bytes(), activityFileMode); err != nil {
		return err //nolint:wrapcheck // as in add
	}
	if err := os.Rename(tmp, l.path); err != nil {
		return err //nolint:wrapcheck // as in add
	}
	l.size = int64(b.Len())
	return nil
}

func (l *activityLog) readFile() ([]activityEntry, error) {
	f, err := os.Open(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller says which file
	}
	defer func() { _ = f.Close() }()
	var out []activityEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, scanStart), auditLineMax)
	for sc.Scan() {
		var e activityEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out, sc.Err() //nolint:wrapcheck // as above
}

func (l *activityLog) since(from time.Time, limit int, keep func(*activityEntry) bool) ([]activityEntry, error) {
	l.mu.Lock()
	var all []activityEntry
	var err error
	if l.path == "" {
		all = slices.Clone(l.mem)
	} else {
		all, err = l.readFile()
	}
	l.mu.release()
	if err != nil {
		return nil, err
	}
	out := []activityEntry{}
	for i := len(all) - 1; i >= 0; i-- {
		if e := &all[i]; !e.At.Before(from) && keep(e) {
			out = append(out, *e)
		}
	}
	slices.SortStableFunc(out, func(a, b activityEntry) int { return b.At.Compare(a.At) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type activityHandler struct {
	slog.Handler

	log   *activityLog
	attrs []slog.Attr
}

func withActivity(l *slog.Logger, log *activityLog) *slog.Logger {
	return slog.New(activityHandler{Handler: l.Handler(), log: log})
}

func (h activityHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.Handler.Enabled(ctx, level)
}

func (h activityHandler) Handle(ctx context.Context, rec slog.Record) error { //nolint:gocritic // slog.Handler takes the record by value
	if e := activityEntryOf(&rec, h.attrs); e != nil {
		if v, ok := ctx.Value(changedValuesKey{}).(changedValuesOf); ok {
			e.Named, e.Details[detailSettings] = e.Details[detailSettings], v.line
			e.Changes, e.More = v.changes, v.more
		}
		if q, ok := ctx.Value(askedKey{}).(*assist.Request); ok {
			e.askedBy(q)
		}
		if err := h.log.add(e); err != nil && h.Handler.Enabled(ctx, slog.LevelError) {
			_ = h.Handler.Handle(ctx, slog.NewRecord(time.Now(), slog.LevelError, "keeping the activity log: "+err.Error(), 0))
		}
	}
	if !h.Handler.Enabled(ctx, rec.Level) {
		return nil
	}
	return h.Handler.Handle(ctx, rec) //nolint:wrapcheck // a handler's error is the logger's, passed on as it is
}

const userKey = "user"

func activityEntryOf(rec *slog.Record, attrs []slog.Attr) *activityEntry {
	if rec.Level < slog.LevelInfo || rec.Level >= slog.LevelError {
		return nil
	}
	e := &activityEntry{At: rec.Time.UTC(), What: rec.Message}
	take := func(a slog.Attr) bool {
		switch a.Key {
		case userKey:
			e.User = a.Value.String()
		case "cluster":
			e.Cluster = a.Value.String()
		case severityError:
			e.Failed = true
		default:
			if e.Details == nil {
				e.Details = map[string]string{}
			}
			e.Details[a.Key] = a.Value.String()
		}
		return true
	}
	for _, a := range attrs {
		take(a)
	}
	rec.Attrs(take)
	if e.User == "" {
		return nil
	}
	return e
}

func (h activityHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return activityHandler{Handler: h.Handler.WithAttrs(attrs), log: h.log, attrs: slices.Concat(h.attrs, attrs)}
}

func (h activityHandler) WithGroup(name string) slog.Handler {
	return h.Handler.WithGroup(name)
}
