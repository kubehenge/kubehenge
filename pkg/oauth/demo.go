package oauth

const heldYears = 100

// Hold keeps a consent request that does not run out, for the demo.
func (s *Server) Hold(id, name, redirect string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[id] = &pending{name: name, redirect: redirect, issuer: s.issuer(), expires: s.config.Now().AddDate(heldYears, 0, 0)}
}
