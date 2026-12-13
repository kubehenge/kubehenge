package templates

import (
	"fmt"
)

const (
	// talosUnprivilegedMinor is the first Talos minor version whose imager needs no loop device, so
	// no privilege and no /dev. Earlier imagers attach one (losetup.Attach in pkg/imager/out.go),
	// which only the privileged run inside the builder VM, thrown away after the bake, allows.
	talosUnprivilegedMinor = 13
	// talosDiskGiB holds the imager's raw image, 4247 MiB from v1.11 and 2247 MiB for v1.10, and
	// stays far below the 20 GiB a Talos machine's disk is at least, as a clone of the template
	// must never be larger than a machine's disk.
	talosDiskGiB = 5
	// talosRawDiskSize is Sidero's MinRAWDiskSize. The imager adds its own partitions to it, so the
	// raw images have the sizes of the Image Factory's.
	talosRawDiskSize = 1306525696
	// talosImagerName is what the builder calls the imager's image once it has loaded it from the
	// medium.
	talosImagerName = "localhost/kubehenge-talos-imager:pinned"
	// The folders of el/talos.sh that hold the installer base's and the guest agent's layouts, as
	// the imager sees them: the profile reads them by these paths.
	talosInstallerBasePath = "/oci/installer-base"
	talosGuestAgentPath    = "/oci/guest-agent"
)

// talosProfile is the imager profile of a release's nocloud image: the pinned installer base and
// the QEMU guest agent, read from the OCI layouts el/talos.sh unpacks from the medium, written to a
// raw disk with no bootloader chosen, so that the imager picks the dual boot of the Image Factory's
// own images. It holds no kernel, which the imager's image has. The imager still parses each
// imageRef, so it stays beside the ociPath that takes its place for the pull.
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

// talosImages are the images of the Talos bake's medium, in the order el/talos.sh reads them
// (images/00.tar and on): the imager, the installer base and the guest agent.
func talosImages(pin TalosPin) []MediumImage {
	return []MediumImage{
		{Ref: pin.ImagerRef(), Name: talosImagerName},
		{Ref: pin.InstallerBaseRef(), Name: "installer-base"},
		{Ref: pin.GuestAgentRef(), Name: "guest-agent"},
	}
}

// imagerTooling is all the builder installs to run the imager.
var imagerTooling = []string{"podman", "crun"}

// talosRecipe bakes a Talos release in the builder VM, which has no network device: the pinned
// imager runs from the medium and writes the nocloud disk onto the template's own disk, which is
// never booted.
func (f *elFamily) talosRecipe(r *Release, b *Bake) (Recipe, error) {
	if b.Talos.Imager == "" {
		return Recipe{}, lasting(fmt.Errorf("this Kubehenge build pins no Talos %s", b.TalosVersion))
	}
	minor, err := TalosMinor(b.TalosVersion)
	if err != nil {
		return Recipe{}, lasting(err)
	}
	// The VM has no network, so no proxy: the runner went through it for the medium.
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
