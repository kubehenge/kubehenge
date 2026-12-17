package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/installer"
	"github.com/kubehenge/kubehenge/pkg/release"
)

type healthReporter struct {
	w       io.Writer
	live    bool
	started appliance.HealthStage
	printed bool
	drawn   bool
}

const clearLine = "\r\x1b[K"

func (r *healthReporter) report(e appliance.HealthEvent) {
	switch e.Stage {
	case appliance.StageConnecting:
		r.wait(e.Stage, fmt.Sprintf("Connecting to %s, waiting up to %s", e.Address, span(e.Total)),
			fmt.Sprintf("Connecting to %s, %s left", e.Address, span(e.Left)))
	case appliance.StageCertificate:
		r.line("Certificate matches " + e.File)
	case appliance.StageAnswered:
		r.line("Answered after " + span(e.Elapsed))
	case appliance.StageSettling:
		r.wait(e.Stage, "Staying up for "+span(e.Total), fmt.Sprintf("Staying up, %s left", span(e.Left)))
	case appliance.StageStayedUp:
		r.line("Stayed up for " + span(e.Total))
	}
}

func (r *healthReporter) wait(stage appliance.HealthStage, start, tick string) {
	if r.live {
		r.print(clearLine + tick)
		r.drawn = true
		return
	}
	if !r.printed || r.started != stage {
		r.print(start + "\n")
	}
	r.started, r.printed = stage, true
}

func (r *healthReporter) line(text string) {
	r.finish()
	r.print(text + "\n")
}

func (r *healthReporter) finish() {
	if r.drawn {
		r.print(clearLine)
		r.drawn = false
	}
}

func (r *healthReporter) print(s string) { _, _ = io.WriteString(r.w, s) }

const secondsPerMinute = 60

func span(d time.Duration) string {
	secs := int(math.Ceil(d.Seconds()))
	switch {
	case secs < secondsPerMinute:
		return fmt.Sprintf("%d s", secs)
	case secs%secondsPerMinute == 0:
		return fmt.Sprintf("%d min", secs/secondsPerMinute)
	}
	return fmt.Sprintf("%d min %d s", secs/secondsPerMinute, secs%secondsPerMinute)
}

type healthVerdict struct {
	Healthy              bool    `json:"healthy"`
	Address              string  `json:"address"`
	Version              string  `json:"version,omitempty"`
	AnsweredAfterSeconds float64 `json:"answeredAfterSeconds,omitempty"`
	StayedUpSeconds      float64 `json:"stayedUpSeconds,omitempty"`
	Error                string  `json:"error,omitempty"`
	Next                 string  `json:"next,omitempty"`
}

type healthError struct {
	err  error
	next string
}

func (f *healthError) Error() string {
	return "not healthy: " + strings.TrimRight(f.err.Error(), ". ") + ". " + f.next
}
func (f *healthError) Unwrap() error { return f.err }

func nextStep(err error) string {
	if _, ok := errors.AsType[*appliance.CertificateError](err); ok {
		return "Check that --cert and --stored-cert name the certificate the interface should serve"
	}
	return "Read the interface's log with journalctl -u kubehenge.service"
}

func (o *applianceOptions) runHealth(cmd *cobra.Command) error {
	check := o.check
	if _, err := os.Stat(check.CertFile); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s does not exist: run this in the appliance, or name the interface's certificate with --cert", check.CertFile)
	}
	var verdict healthVerdict
	var reporter *healthReporter
	if !o.quiet {
		out := cmd.ErrOrStderr()
		reporter = &healthReporter{w: out, live: isTerminal(os.Stderr) && installer.CanDrawScreen(os.Getenv("TERM"))}
	}
	check.Report = func(e appliance.HealthEvent) {
		if e.Stage == appliance.StageAnswered {
			verdict.AnsweredAfterSeconds = e.Elapsed.Seconds()
		}
		if e.Stage == appliance.StageStayedUp {
			verdict.StayedUpSeconds = e.Total.Seconds()
		}
		if reporter != nil {
			reporter.report(e)
		}
	}
	err := check.Healthy(cmd.Context())
	if reporter != nil {
		reporter.finish()
	}
	verdict.Address = check.Address
	if err != nil {
		if o.quiet {
			return err //nolint:wrapcheck // the check's own message, which the upgrade script prints
		}
		failure := &healthError{err: err, next: nextStep(err)}
		verdict.Error, verdict.Next = err.Error(), failure.next
		if o.output != "" {
			if jerr := printVerdict(cmd, &verdict, o.output); jerr != nil {
				return jerr
			}
		}
		return failure
	}
	verdict.Healthy, verdict.Version = true, release.Version
	switch {
	case o.quiet:
		return nil
	case o.output != "":
		return printVerdict(cmd, &verdict, o.output)
	}
	return say(cmd, fmt.Sprintf("Healthy: Kubehenge %s answers on %s", release.Version, check.Address))
}

func printVerdict(cmd *cobra.Command, v *healthVerdict, format string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encoding the verdict: %w", err)
	}
	return printAnswer(cmd, raw, format)
}
