package templates

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
)

const leapName = "leap"

const OpenSUSEKeyFingerprint = "AD485664E901B867051AB15F35A2F86E29B700A4"

//go:embed keys/opensuse.asc
var openSUSEKey []byte

type leap struct{}

func (leap) Name() string  { return leapName }
func (leap) Title() string { return "openSUSE Leap" }
func (leap) MAC() MAC      { return SELinux }

func (leap) Releases() []Release {
	return []Release{{
		Name:       "16.1",
		Build:      "",
		Mode:       Transactional,
		Unreleased: "openSUSE has not released Leap 16.1 yet, and Kubehenge builds no release candidates",
	}}
}

func (leap) Image(ctx context.Context, s *Sources, r *Release) (Resolved, error) {
	if r.Build == "" {
		return Resolved{}, errors.New("no build of openSUSE Leap " + r.Name + " is named yet")
	}
	file := fmt.Sprintf("Leap-%s-Immutable.x86_64-Base-qcow-%s.qcow2", r.Name, r.Build)
	return s.signedImage(ctx, &pinnedImage{
		signer: signingKey{name: "openSUSE", armoured: openSUSEKey, fingerprint: OpenSUSEKeyFingerprint},
		dirs:   []string{"https://download.opensuse.org/distribution/leap/" + r.Name + "/appliances"},
		file:   file,
		sums:   file + ".sha256",
		sha256: r.SHA256,
		saveAs: "leap-" + r.Name + "-" + r.Build,
	})
}

func (leap) Keys(_ *Release, b *Bake) []RepositoryKey { return keysOf(leapRepositories(b)) }

func (leap) Recipe(_ *Release, b *Bake, keys map[string]string) (Recipe, error) {
	return leapRecipe(b, keys)
}
