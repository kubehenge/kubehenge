package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const DefaultIndex = "https://kubehenge.dev/releases/index.json"

const (
	healthWait                 = 2 * time.Minute
	healthSettle               = 20 * time.Second
	privateKeyMode os.FileMode = 0o600
	signatureMode  os.FileMode = 0o644
)

func releaseIndexDefault() string {
	if v := os.Getenv("KUBEHENGE_RELEASE_INDEX"); v != "" {
		return v
	}
	return DefaultIndex
}

func updateCheck() *appliance.ServiceCheck {
	return &appliance.ServiceCheck{
		CertFile: appliance.InstallerCertificatePath, StoredFile: appliance.InterfaceCertificatePath, Address: "127.0.0.1:443", Wait: healthWait, Settle: healthSettle,
	}
}

func newUpdateCommand() *cobra.Command {
	check := updateCheck()
	u := appliance.Updater{
		Root: "/", Restart: appliance.RestartService, Reload: appliance.ReloadUnits, Healthy: check.Healthy,
		Current: release.Version, Keys: release.PublicKeys(),
	}
	var spool string
	var recovering, afterStop bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Carry out an upgrade the appliance's interface asked for",
		Long: `Carry out an upgrade the appliance's interface asked for.

Run as root by kubehenge-update.service when a request appears in the spool. It installs only a
release named in the index signed by Kubehenge's release key, and only one newer than itself.

With --recover it undoes an upgrade a reboot or a kill cut off in the middle, and takes no
request. kubehenge.service runs it so before the interface starts.

With --after-stop it does the same once the updater's own run has ended, and restarts the interface
on the release it puts back. kubehenge-update.service runs it so after every end of the run,
including a kill. After a run that ended itself it changes nothing.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			u.Spool = appliance.Spool(spool)
			if afterStop {
				if err := u.RecoverAfterStop(cmd.Context()); err != nil {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "kubehenge update --after-stop:", err)
				}
				return nil
			}
			if recovering {
				err := u.Recover(cmd.Context())
				if errors.Is(err, appliance.ErrRecovered) {
					return err //nolint:wrapcheck // the updater's own words, which the journal shows as they are
				}
				if err != nil {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "kubehenge update --recover:", err)
				}
				return nil
			}
			u.HTTP = savedProxyClient(u.ApplianceDir, "", 0)
			return u.Run(cmd.Context())
		},
	}
	cmd.Flags().BoolVar(&recovering, "recover", false, "undo an upgrade cut off in the middle, and take no request")
	cmd.Flags().BoolVar(&afterStop, "after-stop", false, "undo an upgrade the updater's run left cut off, restart the interface on it, and take no request")
	cmd.MarkFlagsMutuallyExclusive("recover", "after-stop")
	cmd.Flags().StringVar(&spool, "spool", defaultUpdateSpool, "the updater's spool directory")
	cmd.Flags().StringVar(&u.ApplianceDir, "appliance-dir", "/var/lib/kubehenge", "the interface's state directory. No upgrade starts while a management cluster run holds its lock")
	cmd.Flags().StringVar(&u.Index, "index", releaseIndexDefault(), "URL of the signed release index (env KUBEHENGE_RELEASE_INDEX)")
	return cmd
}

func newReleaseCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Pin RKE2 and k3s releases",
	}
	keys := release.PublicKeys()
	maintainer := []*cobra.Command{newPinsCommand(), newKeygenCommand(), newSignCommand(keys), newIndexCommand(keys), newRenewCommand(keys)}
	for _, c := range maintainer {
		c.Hidden = true
	}
	cmd.AddCommand(slices.Concat([]*cobra.Command{newReleasePinCommand(), newReleaseUnpinCommand()}, maintainer)...)
	return cmd
}

const pinsTimeout = 30 * time.Minute

var pinsSources = struct{ api, github, raw, registry string }{
	api: "https://api.github.com", github: "https://github.com", raw: "https://raw.githubusercontent.com", registry: "https://ghcr.io",
}

func newPinsCommand() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "pins FILE",
		Short: "Pin the RKE2, k3s and Talos releases a pins file lacks, or check its Talos pins' content",
		Long: `Add to a pins file every RKE2, k3s and Talos release it lacks,
for each minor version a new cluster may start on and the one before. An RKE2 or k3s pin is the
SHA-256 of the release's checksum file and of its install script, as they are now. A Talos pin is
the digests of Sidero's imager, installer base and extensions image and of the QEMU guest agent. A
pin already there never changes. With GH_TOKEN set, it reads GitHub's API at a higher rate limit.

--check reads each Talos pin by its digests and checks that its images name its release. It checks
no signature.`,
		Args: argsSay(cobra.ExactArgs(1), "give the pins file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("the pins: %w", err)
			}
			pins, err := provisioner.ParseReleasePins(string(raw))
			if err != nil {
				return err //nolint:wrapcheck // names the file's line
			}
			client := &http.Client{Timeout: time.Minute}
			ctx, cancel := context.WithTimeout(cmd.Context(), pinsTimeout)
			defer cancel()
			if check {
				pinner := &provisioner.ReleasePinner{HTTP: client, Registry: pinsSources.registry}
				if err = pinner.CheckTalos(ctx, pins); err != nil {
					return err //nolint:wrapcheck // names the release and the image
				}
				if _, err = fmt.Fprintf(cmd.OutOrStdout(), "checked %d Talos pins by digest\n", len(pins.Talos())); err != nil {
					return fmt.Errorf("printing: %w", err)
				}
				return nil
			}
			pinner := &provisioner.ReleasePinner{
				HTTP: client, API: pinsSources.api, Token: os.Getenv("GH_TOKEN"), Registry: pinsSources.registry,
				Checksums: &provisioner.ReleaseChecksums{HTTP: client, GitHub: pinsSources.github, Raw: pinsSources.raw},
			}
			added, err := pinner.Pin(ctx, pins)
			if writeErr := os.WriteFile(args[0], []byte(pins.Format(provisioner.PinsHeader(string(raw)))), signatureMode); writeErr != nil { //nolint:gosec // a public list
				return fmt.Errorf("the pins: %w", writeErr)
			}
			for _, v := range added {
				if _, printErr := fmt.Fprintln(cmd.OutOrStdout(), "pinned", v); printErr != nil {
					return fmt.Errorf("printing: %w", printErr)
				}
			}
			return err //nolint:wrapcheck // names the release and the address
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "check the Talos pins by their digests, and write nothing")
	return cmd
}

func newKeygenCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "keygen FILE",
		Short: "Make a release key pair and print the public key, as a line for pkg/release/release.pub",
		Args:  argsSay(cobra.ExactArgs(1), "give the file to write the private key to"),
		RunE: func(cmd *cobra.Command, args []string) error {
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return fmt.Errorf("making the key pair: %w", err)
			}
			f, err := os.OpenFile(args[0], os.O_WRONLY|os.O_CREATE|os.O_EXCL, privateKeyMode)
			if err != nil {
				return fmt.Errorf("the private key file: %w", err)
			}
			if _, err = f.WriteString(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n"); err != nil {
				_ = f.Close()
				return fmt.Errorf("the private key file: %w", err)
			}
			if err = f.Close(); err != nil {
				return fmt.Errorf("the private key file: %w", err)
			}
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), base64.StdEncoding.EncodeToString(pub)); err != nil {
				return fmt.Errorf("writing the public key: %w", err)
			}
			return nil
		},
	}
}

func newSignCommand(trusted []ed25519.PublicKey) *cobra.Command {
	return &cobra.Command{
		Use:   "sign KEY... INDEX",
		Short: "Check an index and write its signatures to <index.json>.sig",
		Args:  argsSay(cobra.MinimumNArgs(2), "give one or more private key files, then the index"),
		RunE: func(_ *cobra.Command, args []string) error {
			keyFiles, indexFile := args[:len(args)-1], args[len(args)-1]
			index, err := os.ReadFile(indexFile) //nolint:gosec // the file the person running the command named
			if err != nil {
				return fmt.Errorf("the index: %w", err)
			}
			var sigs strings.Builder
			var signers []ed25519.PublicKey
			for _, f := range keyFiles {
				key, pub, keyErr := readReleaseKey(f, trusted)
				if keyErr != nil {
					return keyErr
				}
				if slices.ContainsFunc(signers, func(k ed25519.PublicKey) bool { return k.Equal(pub) }) {
					return fmt.Errorf("%s: the same key twice", f)
				}
				signers = append(signers, pub)
				sigs.WriteString(release.Sign(index, key))
				sigs.WriteString("\n")
			}
			ix, err := release.Parse(index, sigs.String(), signers)
			if err != nil {
				return err //nolint:wrapcheck // release.Parse names the index
			}
			if !time.Now().Before(ix.Expires) {
				return errors.New("the release index has expired: renew it before signing")
			}
			if err = os.WriteFile(indexFile+".sig", []byte(sigs.String()), signatureMode); err != nil { //nolint:gosec // a public signature, published beside the index
				return fmt.Errorf("the signature: %w", err)
			}
			return nil
		},
	}
}

func readReleaseKey(path string, trusted []ed25519.PublicKey) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the file the person running the command named
	if err != nil {
		return nil, nil, fmt.Errorf("the private key file: %w", err)
	}
	seed, err := base64.StdEncoding.DecodeString(string(trimNewline(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, nil, fmt.Errorf("%s: the private key file holds no Ed25519 seed", path)
	}
	key := ed25519.NewKeyFromSeed(seed)
	pub, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		return nil, nil, errors.New("the private key has no Ed25519 public key")
	}
	if len(trusted) > 0 && !slices.ContainsFunc(trusted, func(k ed25519.PublicKey) bool { return k.Equal(pub) }) {
		return nil, nil, fmt.Errorf("%s: the private key is not a release key this build trusts (pkg/release/release.pub)", path)
	}
	return key, pub, nil
}

func newRenewCommand(keys []ed25519.PublicKey) *cobra.Command {
	return &cobra.Command{
		Use:   "renew INDEX",
		Short: "Write a published index again, expiring two weeks from now",
		Long: `Write the published index at <index.json> again to standard output, expiring two weeks from now.
It is checked against this build's release keys, with its signatures beside it as <index.json>.sig,
whatever its own expiry. Sign the result with "kubehenge release sign".`,
		Args: argsSay(cobra.ExactArgs(1), "give the published index.json"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(keys) == 0 {
				return errors.New("this build carries no release key to check the index with")
			}
			ix, err := previousIndex(args[0], keys)
			if err != nil {
				return err
			}
			return writeIndex(cmd, ix)
		},
	}
}

func writeIndex(cmd *cobra.Command, ix *release.Index) error {
	ix.Renew(time.Now())
	out, err := ix.Marshal()
	if err != nil {
		return fmt.Errorf("the index: %w", err)
	}
	if _, err = cmd.OutOrStdout().Write(out); err != nil {
		return fmt.Errorf("writing the index: %w", err)
	}
	return nil
}

func newIndexCommand(keys []ed25519.PublicKey) *cobra.Command {
	var previous string
	var add release.Release
	var tofu release.Artefact
	cmd := &cobra.Command{
		Use:   "index",
		Short: "Write the next release index, adding one release to the verified previous one",
		Long: `Write the next release index to standard output, expiring two weeks from now. It is the previous
published index, checked against this build's release keys, with one newer release added. Sign the
result with "kubehenge release sign".`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ix := &release.Index{Releases: []release.Release{}}
			if previous != "" {
				var err error
				if ix, err = previousIndex(previous, keys); err != nil {
					return err
				}
			}
			if tofu != (release.Artefact{}) {
				add.Tofu = &tofu
			}
			if err := ix.Add(add); err != nil {
				return fmt.Errorf("release %s: %w", add.Version, err)
			}
			return writeIndex(cmd, ix)
		},
	}
	f := cmd.Flags()
	f.StringVar(&previous, "previous", "", "the previous release's index.json, with its signature beside it as index.json.sig. Empty for the first release")
	f.StringVar(&add.Version, "version", "", "the new release's version")
	f.StringVar(&add.URL, "url", "", "https URL of the new release's archive")
	f.StringVar(&add.SHA256, "sha256", "", "SHA-256 of the archive, in hex")
	f.StringVar(&tofu.Version, "tofu-version", "", "the OpenTofu release the new release's appliance runs")
	f.StringVar(&tofu.URL, "tofu-url", "", "https URL of that OpenTofu archive")
	f.StringVar(&tofu.SHA256, "tofu-sha256", "", "SHA-256 of the OpenTofu archive, in hex")
	f.BoolVar(&add.KeepsMachines, "keeps-machines", false, "upgrading to the new release from the previous one rebuilds no cluster machine")
	for _, name := range []string{"version", urlKey, "sha256"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func previousIndex(path string, keys []ed25519.PublicKey) (*release.Index, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the file the person running the command named
	if err != nil {
		return nil, fmt.Errorf("the previous index: %w", err)
	}
	sig, err := os.ReadFile(path + ".sig") //nolint:gosec // beside the file the person running the command named
	if err != nil {
		return nil, fmt.Errorf("the previous index's signature: %w", err)
	}
	ix, err := release.Verify(raw, string(sig), keys)
	if err != nil {
		return nil, fmt.Errorf("the previous index: %w", err)
	}
	return ix, nil
}
