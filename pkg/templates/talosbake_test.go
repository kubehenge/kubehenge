package templates

import (
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

var testTalosPin = TalosPin{
	Imager:        "sha256:" + strings.Repeat("a", 64),
	InstallerBase: "sha256:" + strings.Repeat("b", 64),
	Extensions:    "sha256:" + strings.Repeat("c", 64),
	GuestAgent:    "10.1.2@sha256:" + strings.Repeat("d", 64),
}

func TestTalosProfileIsLiteral(t *testing.T) {
	t.Parallel()
	want := `arch: amd64
platform: nocloud
secureboot: false
version: v1.14.5
input:
  baseInstaller:
    imageRef: ghcr.io/siderolabs/installer-base@sha256:` + strings.Repeat("b", 64) + `
    ociPath: /oci/installer-base
  systemExtensions:
    - imageRef: ghcr.io/siderolabs/qemu-guest-agent:10.1.2@sha256:` + strings.Repeat("d", 64) + `
      ociPath: /oci/guest-agent
output:
  kind: image
  outFormat: raw
  imageOptions:
    diskSize: 1306525696
    diskFormat: raw
`
	if got := talosProfile("v1.14.5", testTalosPin); got != want {
		t.Errorf("talosProfile =\n%s\nwant\n%s", got, want)
	}
}

type schematicExtensions struct {
	OfficialExtensions []string `json:"officialExtensions"`
}

type schematicCustomisation struct {
	SystemExtensions schematicExtensions `json:"systemExtensions"`
}

// schematicFile is the part of a schematic the extensions check reads.
type schematicFile struct {
	// The Image Factory's own key.
	Customisation schematicCustomisation `json:"customization"` // spellchecker:disable-line
}

type profileExtension struct {
	ImageRef string `json:"imageRef"`
	OCIPath  string `json:"ociPath"`
}

type profileInput struct {
	SystemExtensions []profileExtension `json:"systemExtensions"`
}

// profileFile is the part of an imager profile the extensions check reads.
type profileFile struct {
	Input profileInput `json:"input"`
}

func TestTalosProfileAndSchematicCarryTheSameExtensions(t *testing.T) {
	t.Parallel()
	var schematic schematicFile
	if err := yaml.Unmarshal([]byte(TalosSchematic), &schematic); err != nil {
		t.Fatal(err)
	}
	var profile profileFile
	if err := yaml.Unmarshal([]byte(talosProfile("v1.14.5", testTalosPin)), &profile); err != nil {
		t.Fatal(err)
	}
	// The profile reads the guest agent from the layout the medium's third image unpacks to.
	if got := profile.Input.SystemExtensions; len(got) != 1 || got[0].OCIPath != talosGuestAgentPath || got[0].ImageRef != testTalosPin.GuestAgentRef() {
		t.Errorf("the profile holds %+v, want the guest agent's layout alone", got)
	}
	repository, _, _ := strings.Cut(strings.TrimPrefix(talosImages(testTalosPin)[2].Ref, "ghcr.io/"), ":")
	want := []string{"siderolabs/qemu-guest-agent"}
	if got := schematic.Customisation.SystemExtensions.OfficialExtensions; !slices.Equal(got, want) {
		t.Errorf("the schematic holds %v, want %v", got, want)
	}
	if repository != want[0] {
		t.Errorf("the medium holds the extension %s, want %s", repository, want[0])
	}
}

func TestTalosRecipeWritesTheTemplatesDisk(t *testing.T) {
	t.Parallel()
	f, r, err := Available(DefaultNodeOS.Base())
	if err != nil {
		t.Fatal(err)
	}
	const ca = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	// A proxy is the runner's alone: the VM has no network to use it on.
	proxy := &GuestProxy{URL: "http://proxy.example.test:3128", NoProxy: "10.0.0.0/8", CABundle: ca}
	bake := func(release string) Bake {
		return Bake{NodeOS: DefaultNodeOS.Base(), Distribution: Talos, TalosVersion: release, Talos: testTalosPin, Proxy: proxy}
	}

	b := bake("v1.14.5")
	recipe, err := f.Recipe(&r, &b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if recipe.Image != nil || recipe.BootLog || recipe.Cleanup != nil || recipe.Log != buildLog || recipe.DiskGiB != 5 ||
		recipe.BuilderDiskGiB != 20 || recipe.MemoryMiB != 4096 || len(recipe.Checks) != 1 || !slices.Equal(recipe.Checks[0], builtCheck) {
		t.Errorf("recipe = %+v", recipe)
	}
	if recipe.Medium == nil || recipe.Medium.Tools != "" || len(recipe.Medium.Repos) == 0 || !slices.Equal(recipe.Medium.Tooling, imagerTooling) {
		t.Errorf("medium = %+v", recipe.Medium)
	}
	wantImages := []string{testTalosPin.ImagerRef(), testTalosPin.InstallerBaseRef(), testTalosPin.GuestAgentRef()}
	for i, im := range recipe.Medium.Images {
		if i >= len(wantImages) || im.Ref != wantImages[i] || !strings.Contains(im.Ref, "@sha256:") {
			t.Errorf("image %d is %+v, want %v", i, im, wantImages)
		}
	}
	c, files := parseCloudConfig(t, recipe.UserData)
	for name, want := range map[string]string{
		"el/talos-imager":       talosImagerName + "\n",
		"el/talos-profile.yaml": talosProfile("v1.14.5", testTalosPin),
	} {
		if files[name] != want {
			t.Errorf("%s = %q, want %q", name, files[name], want)
		}
	}
	for _, name := range []string{"el/talos.sh", "el/build.sh", "el/medium.sh"} {
		if _, ok := files[name]; !ok {
			t.Errorf("the bake writes no %s", name)
		}
	}
	for name := range files {
		if strings.HasPrefix(name, "proxy/") {
			t.Errorf("the bake writes %s, for a VM with no network", name)
		}
	}
	if _, ok := files["el/talos-privileged"]; ok {
		t.Error("v1.14.5's imager is marked privileged")
	}
	last := c.Runcmd[len(c.Runcmd)-1]
	if !strings.Contains(last[len(last)-1], "sh /var/lib/kubehenge-build/el/build.sh talos 2>&1") {
		t.Errorf("the build is %q", last[len(last)-1])
	}

	b = bake("v1.12.12")
	recipe, err = f.Recipe(&r, &b, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, files = parseCloudConfig(t, recipe.UserData)
	if _, ok := files["el/talos-privileged"]; !ok {
		t.Error("v1.12.12's imager is not marked privileged")
	}
}

func TestTheBuilderHandsTheBakeItsPin(t *testing.T) {
	t.Parallel()
	b := &Builder{Sources: &Sources{TalosPins: map[string]TalosPin{"v1.14.5": testTalosPin}}}
	good, err := Plan(&Request{Distribution: Talos, TalosVersion: "v1.14.5"})
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := b.recipe(t.Context(), good.Bake)
	if err != nil {
		t.Fatal(err)
	}
	_, files := parseCloudConfig(t, recipe.UserData)
	if want := talosImagerName + "\n"; files["el/talos-imager"] != want {
		t.Errorf("el/talos-imager = %q, want %q", files["el/talos-imager"], want)
	}
	if good.Bake.Talos != (TalosPin{}) {
		t.Error("the planned bake carries a pin")
	}

	unpinned, err := Plan(&Request{Distribution: Talos, TalosVersion: "v1.14.99"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.recipe(t.Context(), unpinned.Bake)
	if err == nil || !strings.Contains(err.Error(), "v1.14.99") || !strings.Contains(err.Error(), "pins no Talos") || !Final(err) {
		t.Errorf("an unpinned release gave %v, final %v", err, Final(err))
	}
}

func TestDefaultSourcesOfferTheGivenPins(t *testing.T) {
	t.Parallel()
	got, err := DefaultSources(map[string]TalosPin{"v1.14.5": testTalosPin, "v1.13.4": testTalosPin}).TalosReleases(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"v1.13.4", "v1.14.5"}; !slices.Equal(got, want) {
		t.Errorf("DefaultSources offers %v, want %v", got, want)
	}
}

// build.sh hands a Talos bake to talos.sh after installing podman from the medium, since no node
// image is composed and the VM has no network.
func TestBuildScriptHandsATalosBakeToTheImager(t *testing.T) {
	t.Parallel()
	script, err := recipeFiles.ReadFile("el/build.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"medium_repository /etc/yum.repos.d", "dnf -y install --setopt=install_weak_deps=False podman crun", `exec sh el/talos.sh "${target}"`} {
		if !strings.Contains(string(script), want) {
			t.Errorf("el/build.sh lacks %s", want)
		}
	}
}
