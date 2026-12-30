package assist

import (
	"context"
	"time"
)

func (r *Request) pending() bool { return r.State == Waiting || r.State == Delayed }

func (r *Request) hold(why string) { r.State, r.Held, r.RunsAt = Waiting, why, time.Time{} }

func (s *Store) Due(ctx context.Context, id string) (Request, error) {
	return s.move(ctx, id, widens, func(r *Request) { r.State = Acting }, Delayed)
}

func (s *Store) Hold(ctx context.Context, id, why string) (Request, error) {
	return s.move(ctx, id, narrows, func(r *Request) { r.hold(why) }, Delayed)
}

func (s *Store) Waited(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.began[id]
	return ok && s.now().Sub(at) >= LossDelay
}

func (s *Store) Restarted(ctx context.Context) ([]Request, error) {
	var out []Request
	err := s.read(ctx, func(c *contents) {
		for _, id := range s.restarted {
			if r := c.request(id); r != nil && r.State == Delayed {
				out = append(out, r.clone())
			}
		}
		s.restarted = nil
	})
	return out, err
}

func (s *Store) SetBackup(ctx context.Context, id, backup string) (Request, error) {
	return s.move(ctx, id, narrows, func(r *Request) { r.Backup = backup }, Delayed)
}
