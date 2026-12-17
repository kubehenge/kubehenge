package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
)

func Execute(ctx context.Context, cfg *Config, stdin io.Reader, stdout io.Writer, interactive bool) error {
	if err := cfg.Normalise(); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cfg.CheckOptionFiles(); err != nil {
		return err
	}
	env, err := newEnv(ctx)
	if err != nil {
		return err
	}
	defer env.Cleanup()
	err = executeOn(ctx, env, cfg, ioStreams{in: stdin, out: stdout, errs: os.Stderr}, interactive, os.Getenv("TERM"))
	logRunError(env.Exec, err)
	return err
}

func logRunError(x Exec, err error) {
	if oe, ok := x.(*OSExec); ok && err != nil {
		oe.logf("run failed: %v\n", err)
	}
}

var newEnv = NewEnv

type ioStreams struct {
	in   io.Reader
	out  io.Writer
	errs io.Writer
	size []tea.ProgramOption
}

func executeOn(ctx context.Context, env *Env, cfg *Config, streams ioStreams, interactive bool, term string) error {
	stdin, stdout := streams.in, streams.out
	var err error
	s := &Session{Node: env.Node, Cfg: *cfg}
	newRunner := func(emit func(Event)) *Runner { return env.NewRunner(s, emit) }
	if cfg.Mode() == ModeInstall && !cfg.DryRun && len(s.Node.ApplianceContainers(ctx)) > 0 {
		s.Cfg.Upgrade = true
		if err = s.Cfg.Validate(); err != nil {
			return err
		}
		r := newRunner(nil)
		if err = r.requireAppliance(ctx); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Upgrading the appliance in container %s\n", s.Cfg.CTID)
		if s.Cfg.PVEEntry == optYes {
			_, _ = fmt.Fprintln(stdout, "--pve-entry is ignored: an upgrade does not add the Proxmox VE entry. Add it with the entry's own installer, as the install guide describes")
		}
		return maintain(ctx, s, r, stdout)
	}
	if cfg.Mode() != ModeInstall {
		return maintain(ctx, s, newRunner(nil), stdout)
	}

	plain := !interactive || cfg.Plain || !CanDrawScreen(term)
	if !plain && cfg.Yes && cfg.IP != "" && cfg.PVEEntry != "" {
		if err = s.detect(ctx); err != nil {
			return err
		}
		plain = !s.Questions().Any()
	}
	if plain {
		return RunPlain(ctx, s, newRunner, stdout)
	}
	s.AnswersPath = env.AnswersPath
	if s.Facts == nil && s.AnswersPath != "" {
		s.Saved = loadAnswers(s.AnswersPath)
	}
	model := NewModel(s, newRunner)
	prog := tea.NewProgram(model, append([]tea.ProgramOption{tea.WithInput(stdin), tea.WithOutput(stdout), tea.WithContext(ctx)}, streams.size...)...)
	_, err = prog.Run()
	if errors.Is(err, tea.ErrProgramPanic) {
		model.keep = true
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	model.Shutdown(cleanCtx)
	return model.ended(err, streams)
}

func (m *Model) ended(err error, streams ioStreams) error {
	if err != nil {
		if m.Finished() {
			return nil
		}
		m.repeatOnStop(streams)
		if outcome := m.Outcome(); outcome != "" {
			return fmt.Errorf("run: %w. %s", err, outcome)
		}
		return fmt.Errorf("run: %w", err)
	}
	if m.DryRun() {
		for _, c := range m.S.AllCautions() {
			_, _ = fmt.Fprintln(streams.out, "kubehenge: "+c)
		}
		_, _ = fmt.Fprint(streams.out, dryRunHeading+m.S.PlanText(true))
		return nil
	}
	m.repeatOnStop(streams)
	outcome := m.Outcome()
	if m.Cancelled() {
		if outcome == "" {
			outcome = "Nothing was changed."
		}
		_, _ = fmt.Fprintln(streams.errs, "Cancelled. "+outcome)
		return nil
	}
	if err = m.Err(); err != nil && outcome != "" && outcome != m.Left() {
		return fmt.Errorf("%w. %s", err, outcome)
	}
	return err
}

func (m *Model) repeatOnStop(streams ioStreams) {
	if !m.Finished() && (m.runner != nil || len(m.answered) > 0) {
		printRepeat(streams.errs, &m.S.Cfg, m.runner)
	}
}

func CanDrawScreen(term string) bool {
	return term != "" && term != "dumb"
}

func maintain(ctx context.Context, s *Session, r *Runner, out io.Writer) error {
	if !s.Node.Quorate(ctx) {
		return userErr("this node has no quorum in its Proxmox VE cluster, so it cannot change any container", "Start the other nodes, then run this again")
	}
	if s.Cfg.Mode() == ModeUpgrade {
		_, err := r.Upgrade(ctx, out)
		return err
	}
	res, err := r.ReplaceCertificate(ctx, out)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "\nKubehenge in container %s: %s\nCertificate SHA-256 fingerprint: %s\nValid until: %s\n",
		res.CTID, res.URL, res.Fingerprint, res.ValidUntil.UTC().Format(time.RFC1123))
	return nil
}

func (s *Session) detect(ctx context.Context) error {
	if s.Facts != nil {
		return nil
	}
	if err := s.Prepare(ctx); err != nil {
		return err
	}
	if err := s.FillStorages(AskTies); err != nil {
		return err
	}
	s.Restore(ctx, s.Saved)
	return s.ResolveAPI(ctx, AskTies)
}
