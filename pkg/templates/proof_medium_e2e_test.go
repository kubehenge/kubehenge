//go:build e2e

package templates

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const siteAddress = "172.21.99.1"

func proofDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("KUBEHENGE_PROOF_MEDIUM")
	if dir == "" {
		t.Skip("KUBEHENGE_PROOF_MEDIUM is not set")
	}
	return dir
}

func proofTemplate(t *testing.T, distribution string) Template {
	t.Helper()
	req := Request{Distribution: Kubeadm, KubernetesVersion: env(t, "KUBEHENGE_E2E_KUBERNETES_VERSION", "v1.37.4")}
	if distribution == "k3s" {
		req = Request{Distribution: K3s}
	}
	tmpl, err := Plan(&req)
	if err == nil && tmpl.Refreshed() {
		tmpl, err = tmpl.Build(time.Now())
	}
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func proofLine(claim, name string, err error, evidence string) {
	verdict := "holds"
	if err != nil {
		verdict, evidence = "fails", evidence+" "+err.Error()
	}
	evidence = strings.Join(strings.Fields(evidence), " ")
	fmt.Printf("PROOF %s %s: %s %.900s\n", claim, name, verdict, evidence) //nolint:forbidigo // the proof's output
}

// recording keeps what the builder reads under site/<host>/<path>, as a site would serve it.
func recording(site string) http.RoundTripper {
	inner := &http.Client{}
	return roundTrip(func(r *http.Request) (*http.Response, error) {
		resp, err := inner.Do(r.Clone(r.Context()))
		if err != nil || r.Method != http.MethodGet || resp.StatusCode != http.StatusOK {
			return resp, err
		}
		defer func() { _ = resp.Body.Close() }()
		name := filepath.Join(site, r.URL.Host, filepath.FromSlash(path.Clean("/"+r.URL.Path)))
		if err = os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return nil, err
		}
		f, err := os.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err = io.Copy(f, resp.Body); err != nil {
			return nil, errors.Join(err, f.Close())
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return nil, errors.Join(err, f.Close())
		}
		resp.Body = f
		return resp, nil
	})
}

func fetch(ctx context.Context, client *http.Client, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", address, resp.Status)
	}
	return nil
}

//nolint:paralleltest // a lane runs one proof at a time
func TestProofMediumMake(t *testing.T) {
	dir := proofDir(t)
	site := filepath.Join(dir, "site")
	for _, distribution := range []string{"kubeadm", "k3s"} {
		ctx := context.Background()
		tmpl := proofTemplate(t, distribution)
		b := &Builder{Sources: DefaultSources(nil), Log: t.Logf}
		b.Sources.HTTP = &http.Client{Transport: recording(site)}
		recipe, err := b.recipe(ctx, tmpl.Bake)
		if err == nil && recipe.Medium == nil {
			err = errors.New("the recipe has no medium")
		}
		var image Resolved
		if err == nil {
			image, err = b.Sources.Resolve(ctx, tmpl.Image)
		}
		if err == nil {
			err = fetch(ctx, b.Sources.HTTP, image.URL)
		}
		iso := filepath.Join(dir, distribution+".iso")
		if err == nil {
			media := DefaultSources(nil)
			err = media.BuildMedium(ctx, recipe.Medium, iso)
		}
		evidence := ""
		if info, serr := os.Stat(iso); serr == nil {
			evidence = fmt.Sprintf("a medium of %d bytes", info.Size())
		}
		claim := "2.1"
		if distribution == "k3s" {
			claim = "2.2"
		}
		proofLine(claim, "the "+distribution+" medium is made on "+runtime.GOOS, err, evidence)
	}
}

//nolint:paralleltest // a lane runs one proof at a time
func TestProofMediumBuild(t *testing.T) {
	dir := proofDir(t)
	hosts, err := os.ReadDir(filepath.Join(dir, "site"))
	if err != nil {
		t.Fatal(err)
	}
	mirrors := map[string]string{}
	for _, h := range hosts {
		mirrors["https://"+h.Name()] = "http://" + siteAddress + ":8091/" + h.Name()
	}
	var mu sync.Mutex
	var asked []string
	refuse := roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == siteAddress {
			return http.DefaultTransport.RoundTrip(r)
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(asked, r.URL.Host) {
			asked = append(asked, r.URL.Host)
		}
		return nil, fmt.Errorf("%s is outside the site", r.URL.Host)
	})
	claims := map[string][2]string{"kubeadm": {"2.3", "2.4"}, "k3s": {"2.5", "2.6"}}
	for _, distribution := range []string{"kubeadm", "k3s"} {
		for i, stand := range []bool{false, true} {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
			b := e2eBuilder(t)
			b.Hardware.CPUType = "host"
			b.Sources.HTTP = &http.Client{Transport: refuse, Timeout: time.Minute}
			b.buildMedium = func(_ context.Context, _ *MediumPlan, iso string) error {
				return os.Symlink(filepath.Join(dir, distribution+".iso"), iso)
			}
			name := "today's builder builds " + distribution + " from a medium made earlier with outside hosts refused"
			if stand {
				b.Sources.Mirrors = mirrors
				name = distribution + " builds from that medium once the site also serves the keys, sums and disk image"
			}
			asked = nil
			tmpl := proofTemplate(t, distribution)
			if _, err = b.Delete(ctx, &tmpl); err != nil {
				t.Fatal(err)
			}
			vmid, err := b.Create(ctx, &tmpl)
			proofLine(claims[distribution][i], name, err, fmt.Sprintf("VM %d; outside hosts the builder asked for: %s", vmid, strings.Join(asked, " ")))
			if _, derr := b.Delete(context.Background(), &tmpl); derr != nil {
				t.Log(derr)
			}
			cancel()
		}
	}
}
