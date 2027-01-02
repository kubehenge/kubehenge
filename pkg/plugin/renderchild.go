package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"helm.sh/helm/v4/pkg/chart/v2/loader"
)

// A chart's templates are outside code that may never end, so a child of this binary renders them.
const (
	renderArg     = "kubehenge-render-chart"
	renderTimeout = 30 * time.Second
	renderMemory  = 512 << 20
	renderOutput  = 1 << 20
)

type renderJob struct {
	Chart   Chart  `json:"chart"`
	Archive []byte `json:"archive"`
}

//nolint:gochecknoinits // every binary that reads a chart, a test binary too, must be able to be its own renderer
func init() {
	if len(os.Args) == 2 && os.Args[1] == renderArg {
		os.Exit(renderChild(os.Stdin, os.Stdout, os.Stderr))
	}
}

func renderChild(in io.Reader, out, problem io.Writer) int {
	limitMemory(renderMemory)
	found, err := renderJobFrom(in)
	if err == nil {
		err = json.NewEncoder(out).Encode(found)
	}
	if err != nil {
		_, _ = io.WriteString(problem, err.Error())
		return 1
	}
	return 0
}

func renderJobFrom(in io.Reader) (Reach, error) {
	var job renderJob
	if err := json.NewDecoder(in).Decode(&job); err != nil { //nolint:musttag // both ends are this binary
		return Reach{}, fmt.Errorf("reading the chart: %w", err)
	}
	loaded, err := loader.LoadArchive(bytes.NewReader(job.Archive))
	if err != nil {
		return Reach{}, fmt.Errorf("reading it: %w", err)
	}
	manifests, err := renderChart(loaded, &job.Chart)
	if err != nil {
		return Reach{}, err
	}
	found := newReached()
	for _, manifest := range manifests {
		if err = found.read(manifest, job.Chart.Namespace); err != nil {
			return Reach{}, err
		}
	}
	return found.reach(), nil
}

// renderApart reports a chart that hits the time or memory limit as one that could not be read.
func renderApart(ctx context.Context, job *renderJob) (Reach, error) {
	self, err := os.Executable()
	if err != nil {
		return Reach{}, fmt.Errorf("rendering it: %w", err)
	}
	input, err := json.Marshal(job) //nolint:musttag // both ends are this binary
	if err != nil {
		return Reach{}, fmt.Errorf("rendering it: %w", err)
	}
	limited, cancel := context.WithTimeout(ctx, renderTimeout)
	defer cancel()
	child := exec.CommandContext(limited, self, renderArg) //nolint:gosec // this binary with one fixed argument
	child.WaitDelay = time.Second
	var out, problem bytes.Buffer
	child.Stdin, child.Stdout, child.Stderr = bytes.NewReader(input), &out, &problem
	if err = child.Run(); err != nil {
		var exited *exec.ExitError
		if limited.Err() == nil && errors.As(err, &exited) && exited.ExitCode() == 1 {
			return Reach{}, errors.New(problem.String())
		}
		return Reach{}, errors.New("it could not be read: rendering it took too long or too much memory")
	}
	var found Reach
	if out.Len() > renderOutput {
		return found, errors.New("it could not be read: it renders too much")
	}
	if err = json.Unmarshal(out.Bytes(), &found); err != nil {
		return found, fmt.Errorf("it could not be read: %w", err)
	}
	return found, nil
}
