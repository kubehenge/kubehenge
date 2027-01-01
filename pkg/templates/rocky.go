package templates

import (
	"context"
	_ "embed"
	"fmt"
)

const rockyName = "rocky"

const Rocky10KeyFingerprint = "FC226859C0860BF0DDB95B085B106C736FEDFC85"

//go:embed keys/rocky-10.asc
var rocky10Key []byte

type rocky struct{}

func (rocky) Name() string  { return rockyName }
func (rocky) Title() string { return "Rocky Linux" }
func (rocky) MAC() MAC      { return SELinux }

func (rocky) Releases() []Release {
	return []Release{{
		Name: "10",
		// renovate: datasource=custom.rocky-cloud-images depName=rocky-10
		Build:   "10.3-20261112.0",
		SHA256:  "68eae06d402c8b19e7dca06e85bdc43a3476089afa3ee20d93d0d43cf9871e9e",
		CPUType: "x86-64-v3",
		Mode:    ImageMode,
		FIPS:    true,
	}}
}

func (rocky) Image(ctx context.Context, s *Sources, r *Release) (Resolved, error) {
	minor := elMinor(r)
	file := fmt.Sprintf("Rocky-10-GenericCloud-Base-%s.x86_64.qcow2", r.Build)
	return s.signedImage(ctx, &pinnedImage{
		signer: signingKey{name: "Rocky Linux 10", armoured: rocky10Key, fingerprint: Rocky10KeyFingerprint},
		dirs: []string{
			rocky10EL.mirror + minor + "/images/x86_64",
			rocky10EL.vault + minor + "/images/x86_64",
		},
		file:   file,
		sums:   file + ".CHECKSUM",
		sha256: r.SHA256,
		saveAs: "rocky-" + r.Build,
	})
}

const EPEL10KeyFingerprint = "7D8D15CBFC4E62688591FB2633D98517E37ED158"

var rocky10EL = &elFamily{
	distro: "rocky10", reposPackage: "rocky-repos", key: rocky10Key, fingerprint: Rocky10KeyFingerprint,
	enabled: []elRepository{
		{elBaseOS, "BaseOS/x86_64/os/"},
		{elAppStream, "AppStream/x86_64/os/"},
		{"extras", "extras/x86_64/os/"},
	},
	mirror: "https://dl.rockylinux.org/pub/rocky/", vault: "https://dl.rockylinux.org/vault/rocky/",
	containerd: func(minor string) *repository {
		return containerdRepository("EPEL 10",
			"https://dl.fedoraproject.org/pub/epel/"+minor+"/Everything/x86_64/",
			"https://dl.fedoraproject.org/pub/archive/epel/"+minor+"/Everything/x86_64/",
			&RepositoryKey{Name: "epel", URL: "https://dl.fedoraproject.org/pub/epel/RPM-GPG-KEY-EPEL-10", Fingerprints: []string{EPEL10KeyFingerprint}})
	},
}

func (rocky) Keys(r *Release, b *Bake) []RepositoryKey { return keysOf(rocky10EL.repositories(r, b)) }

func (rocky) Recipe(r *Release, b *Bake, keys map[string]string) (Recipe, error) {
	return rocky10EL.recipe(r, b, keys)
}
