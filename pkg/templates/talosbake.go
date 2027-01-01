package templates

import (
	"fmt"
)

const (
	talosUnprivilegedMinor = 13
	talosDiskGiB           = 5
	talosRawDiskSize       = 1306525696
	talosImagerName        = "localhost/kubehenge-talos-imager:pinned"
	talosInstallerBasePath = "/oci/installer-base"
	talosGuestAgentPath    = "/oci/guest-agent"
)

func talosProfile(release string, pin TalosPin) string {
	return fmt.Sprintf(`arch: amd64
platform: nocloud
secureboot: false
version: %s
input:
  baseInstaller:
    imageRef: %s
    ociPath: %s
  systemExtensions:
    - imageRef: %s
      ociPath: %s
output:
  kind: image
  outFormat: raw
  imageOptions:
    diskSize: %d
    diskFormat: raw
`, release, pin.InstallerBaseRef(), talosInstallerBasePath, pin.GuestAgentRef(), talosGuestAgentPath, talosRawDiskSize)
}

func talosImages(pin TalosPin) []MediumImage {
	return []MediumImage{
		{Ref: pin.ImagerRef(), Name: talosImagerName},
		{Ref: pin.InstallerBaseRef(), Name: "installer-base"},
		{Ref: pin.GuestAgentRef(), Name: "guest-agent"},
	}
}

var imagerTooling = []string{"podman", "crun"}

func (f *elFamily) talosRecipe(r *Release, b *Bake) (Recipe, error) {
	if b.Talos.Imager == "" {
		return Recipe{}, lasting(fmt.Errorf("this Kubehenge build pins no Talos %s", b.TalosVersion))
	}
	minor, err := TalosMinor(b.TalosVersion)
	if err != nil {
		return Recipe{}, lasting(err)
	}
	offline := *b
	offline.Proxy = nil
	files, build, err := recipeBuild(&offline, nil, nil, imageModeFilesDir)
	if err != nil {
		return Recipe{}, err
	}
	files[imageModeFilesDir+"/talos-imager"] = talosImagerName + "\n"
	files[imageModeFilesDir+"/talos-profile.yaml"] = talosProfile(b.TalosVersion, b.Talos)
	if minor < talosUnprivilegedMinor {
		files[imageModeFilesDir+"/talos-privileged"] = ""
	}
	userData, err := bakeUserData(files, build)
	if err != nil {
		return Recipe{}, err
	}
	return Recipe{
		UserData:       userData,
		Checks:         [][]string{builtCheck},
		DiskGiB:        talosDiskGiB,
		BuilderDiskGiB: imageBuilderGiB,
		MemoryMiB:      imageBuilderMiB,
		Log:            buildLog,
		Medium: &MediumPlan{
			Repos: f.composeRepos(elMinor(r)), Tooling: imagerTooling, Images: talosImages(b.Talos),
		},
	}, nil
}
