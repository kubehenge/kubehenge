package provisioner

import (
	"cmp"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/yaml"
)

type GitOps struct {
	Enabled        bool          `json:"enabled"`
	Engine         string        `json:"engine,omitempty"`
	Repository     GitRepository `json:"repository"`
	Auth           string        `json:"auth,omitempty"`
	ExistingSecret string        `json:"existingSecret,omitempty"`
	KnownHosts     string        `json:"knownHosts,omitempty"`
	Hostname       string        `json:"hostname,omitempty"`
	TLSSecret      string        `json:"tlsSecret,omitempty"`
	Admins         []string      `json:"admins,omitempty"`
	SignIn         GitOpsSignIn  `json:"signIn"`
	UI             bool          `json:"ui,omitempty"`
}

type GitRepository struct {
	URL      string `json:"url"`
	Revision string `json:"revision,omitempty"`
	Path     string `json:"path,omitempty"`
	CABundle string `json:"caBundle,omitempty"`
}

func (g *GitOps) checkSecretNames(path *field.Path) field.ErrorList {
	var errs field.ErrorList
	for _, f := range []struct {
		name string
		path *field.Path
	}{
		{g.ExistingSecret, path.Child("existingSecret")},
		{g.SignIn.ExistingSecret, path.Child("signIn", "existingSecret")},
	} {
		if slices.Contains([]string{argoCDRepositorySecret, fluxPullSecret, argoCDClientSecret, fluxWebSecret}, f.name) {
			errs = append(errs, field.Invalid(f.path, f.name, "Kubehenge keeps a Secret of this name in the engine's namespace. Give your Secret another name"))
		}
	}
	return errs
}

func (g *GitOps) checkRepositoryCA() error {
	ca := g.Repository.CABundle
	switch {
	case !strings.HasPrefix(g.Repository.URL, "https://"):
		return errors.New("a certificate authority is for a repository read over https://")
	case g.engine() == flux && g.auth() == gitAuthExisting:
		return errors.New("for Flux with your own Secret, put the authority in that Secret's ca.crt")
	case len(ca) > maxRepositoryCA:
		return fmt.Errorf("at most %d KiB", maxRepositoryCA/kibibyte)
	}
	return checkCAPEM(ca)
}

func checkCAPEM(ca string) error {
	switch {
	case strings.Contains(ca, "PRIVATE KEY"):
		return errors.New("holds a private key. Give the authority's certificate only")
	case !x509.NewCertPool().AppendCertsFromPEM([]byte(ca)):
		return errors.New("holds no PEM certificate")
	}
	return nil
}

func (r *GitRepository) host() string {
	u, err := url.Parse(r.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

type GitOpsSignIn struct {
	ClientID       string `json:"clientID,omitempty"`
	ClientSecret   string `json:"clientSecret,omitempty"`
	ExistingSecret string `json:"existingSecret,omitempty"`
}

const (
	gitopsVariable  = "gitops"
	argoCD          = "argocd"
	flux            = "flux"
	argoCDNamespace = "argocd"
	fluxNamespace   = "flux-system"
	fluxOperator    = "flux-operator"

	gitAuthNone          = "none"
	gitAuthKey           = "deployKey"
	gitAuthToken         = "token"
	gitAuthExisting      = "existingSecret"
	clientSecretStored   = "stored"
	clientSecretExisting = "existingSecret"

	argoCDRepositorySecret = "kubehenge-repository"  //nolint:gosec // a Secret's name, not a credential
	fluxPullSecret         = "kubehenge-gitops"      //nolint:gosec // a Secret's name, not a credential
	argoCDClientSecret     = "kubehenge-oidc-client" //nolint:gosec // a Secret's name, not a credential
	fluxWebSecret          = "kubehenge-flux-web"    //nolint:gosec // a Secret's name, not a credential
	clientSecretKey        = "clientSecret"
	gitCAKey               = "ca.crt"
	kibibyte               = 1024
	maxRepositoryCA        = 64 * kibibyte

	argoCDLocalURL       = "http://localhost:8080"
	bootstrapApplication = "kubehenge"
	// The only name the Flux Operator takes for its FluxInstance.
	fluxInstanceName  = "flux"
	argoCDGroup       = "argoproj.io"
	fluxSolverPolicy  = "kubehenge-acme-http01-solver"
	fluxRequestsPatch = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: all
spec:
  template:
    spec:
      containers:
        - name: manager
          resources:
            requests:
              cpu: 10m
`
)

var (
	applicationGVK    = schema.GroupVersionKind{Group: argoCDGroup, Version: v1alpha1, Kind: "Application"}
	applicationSetGVK = schema.GroupVersionKind{Group: argoCDGroup, Version: v1alpha1, Kind: "ApplicationSet"}
	appProjectGVK     = schema.GroupVersionKind{Group: argoCDGroup, Version: v1alpha1, Kind: "AppProject"}
	fluxInstanceGVK   = schema.GroupVersionKind{Group: "fluxcd.controlplane.io", Version: "v1", Kind: "FluxInstance"}
)

func (g *GitOps) engine() string { return cmp.Or(g.Engine, argoCD) }

func (g *GitOps) on(engine string) bool { return g.Enabled && g.engine() == engine }

func (g *GitOps) auth() string { return cmp.Or(g.Auth, gitAuthNone) }

func (g *GitOps) clientSecret() string { return cmp.Or(g.SignIn.ClientSecret, gitAuthNone) }

func (g *GitOps) sshURL() bool { return strings.HasPrefix(g.Repository.URL, "ssh://") }

func (g *GitOps) knownHostsNeeded() bool {
	return g.sshURL() && (g.auth() != gitAuthExisting || g.engine() != flux)
}

func (g *GitOps) namespace() string {
	if g.engine() == flux {
		return fluxNamespace
	}
	return argoCDNamespace
}

func gitOpsProxy(cluster *clusterv1.Cluster, engine string) string {
	if engine == flux {
		return cluster.Name + "-" + fluxOperator
	}
	return cluster.Name + "-" + argoCD
}

func sshAddress(repository string) (string, error) {
	u, err := url.Parse(repository)
	if err != nil || u.Scheme != "ssh" || u.Hostname() == "" {
		return "", fmt.Errorf("%q is no ssh:// URL with a host", repository)
	}
	return net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "22")), nil
}

func gitRef(revision string) string {
	revision = cmp.Or(revision, "main")
	if strings.HasPrefix(revision, "refs/") {
		return revision
	}
	return "refs/heads/" + revision
}

func targetRevision(revision string) string {
	revision = cmp.Or(revision, "main")
	for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
		if short, ok := strings.CutPrefix(revision, prefix); ok {
			return short
		}
	}
	return revision
}

func adminPolicy(groups []string) (string, error) {
	var csv strings.Builder
	for _, group := range groups {
		if strings.ContainsFunc(group, func(r rune) bool { return r == '"' || unicode.IsControl(r) }) {
			return "", fmt.Errorf("the Argo CD administrator group %q holds a control character or a double quote", group)
		}
		fmt.Fprintf(&csv, "g, %s, role:admin\n", csvField(group))
	}
	return csv.String(), nil
}

func csvField(group string) string {
	if strings.ContainsAny(group, ", ") {
		return `"` + group + `"`
	}
	return group
}

func gitPath(path string) string { return cmp.Or(strings.Trim(path, "/"), ".") }

type OIDCProvider struct {
	IssuerURL            string   `json:"issuerURL"`
	ClientID             string   `json:"clientID"`
	UsernameClaim        string   `json:"usernameClaim,omitempty"`
	UsernamePrefix       *string  `json:"usernamePrefix,omitempty"`
	GroupsClaim          string   `json:"groupsClaim,omitempty"`
	GroupsPrefix         *string  `json:"groupsPrefix,omitempty"`
	Scopes               []string `json:"scopes,omitempty"`
	CertificateAuthority string   `json:"certificateAuthority,omitempty"`
	PublicIssuer         bool     `json:"publicIssuer,omitempty"`
}

func (p *OIDCProvider) usernameClaim() string { return cmp.Or(p.UsernameClaim, "email") }
func (p *OIDCProvider) groupsClaim() string   { return cmp.Or(p.GroupsClaim, "groups") }

func prefix(p *string) string {
	if p == nil {
		return "oidc:"
	}
	return *p
}

func signInProvider(cluster *clusterv1.Cluster) (*OIDCProvider, error) {
	providers, _, err := optionalVariable[[]OIDCProvider](cluster, "oidc")
	if err != nil || len(providers) == 0 {
		return nil, err
	}
	return &providers[0], nil
}

type gitOpsState struct {
	keys         map[string][]byte
	knownHosts   string
	provider     *OIDCProvider
	clientSecret bool
	keyPending   bool
	egress       egressEnv
}

func (g *GitOps) fluxWebOn(state *gitOpsState) bool {
	return g.on(flux) && g.UI && g.Hostname != "" && state.provider != nil && state.clientSecret
}

func gitOpsCharts(charts *Charts, certs *Certificates, g *GitOps, state *gitOpsState) ([]chartProxy, error) {
	if g.engine() == flux {
		return []chartProxy{{fluxOperator, fluxOperator, fluxNamespace, charts.FluxOperator, fluxOperatorValues(certs, g, state)}}, nil
	}
	values, err := argoCDValues(certs, g, state)
	if err != nil {
		return nil, err
	}
	return []chartProxy{{argoCD, argoCD, argoCDNamespace, charts.ArgoCD, values}}, nil
}

func argoCDValues(certs *Certificates, g *GitOps, state *gitOpsState) (map[string]any, error) {
	address := argoCDLocalURL
	if g.Hostname != "" {
		address = "https://" + g.Hostname
	}
	cm := map[string]any{"admin.enabled": false, "exec.enabled": false, urlKey: address}
	rbac := map[string]any{"policy.default": ""}
	policy, err := adminPolicy(g.Admins)
	if err != nil {
		return nil, err
	}
	if p := state.provider; p != nil {
		oidc := map[string]any{
			"name":            "Single sign-on",
			"issuer":          p.IssuerURL,
			"clientID":        cmp.Or(g.SignIn.ClientID, p.ClientID),
			"requestedScopes": append([]string{"openid"}, scopesOf(p)...),
		}
		if p.CertificateAuthority != "" {
			oidc["rootCA"] = p.CertificateAuthority
		}
		if g.clientSecret() != gitAuthNone && state.clientSecret {
			oidc["clientSecret"] = "$" + g.clientSecretName() + ":" + clientSecretKey
		} else {
			oidc["enablePKCEAuthentication"] = true
		}
		config, err := yaml.Marshal(oidc)
		if err != nil {
			return nil, fmt.Errorf("writing Argo CD's sign-in configuration: %w", err)
		}
		cm["oidc.config"] = string(config)
		rbac["scopes"] = "[" + p.groupsClaim() + "]"
		rbac["policy.csv"] = policy
	}
	server := map[string]any{"resources": reserved(cpu10m, memory64Mi)}
	configs := map[string]any{
		"cm":     cm,
		"params": map[string]any{"server.insecure": true},
		"rbac":   rbac,
		"ssh":    map[string]any{"extraHosts": state.knownHosts},
	}
	values := map[string]any{
		"crds":           map[string]any{"keep": false},
		globalKey:        map[string]any{"networkPolicy": map[string]any{createKey: true}},
		"dex":            map[string]any{"enabled": false},
		"notifications":  map[string]any{"enabled": false},
		"configs":        configs,
		"server":         server,
		controllerKey:    map[string]any{"resources": reserved("50m", "128Mi")},
		"repoServer":     map[string]any{"resources": reserved(cpu10m, memory64Mi)},
		"applicationSet": map[string]any{"resources": reserved(cpu10m, memory64Mi)},
		"redis":          map[string]any{"resources": reserved(cpu10m, "32Mi")},
	}
	if ca := g.Repository.CABundle; ca != "" {
		configs["tls"] = map[string]any{"certificates": map[string]any{g.Repository.host(): ca}}
	}
	if g.Hostname != "" {
		tls, annotations := addonIngress(certs, argoCD, g.Hostname, g.TLSSecret)
		ingress := map[string]any{"enabled": true, "hostname": g.Hostname, "extraTls": []any{tls}}
		if annotations != nil {
			ingress["annotations"] = annotations
		}
		server[ingressKey] = ingress
	}
	return values, nil
}

func (g *GitOps) clientSecretName() string {
	if g.clientSecret() == clientSecretExisting {
		return g.SignIn.ExistingSecret
	}
	return argoCDClientSecret
}

func scopesOf(p *OIDCProvider) []string {
	if p.Scopes == nil {
		return []string{"email", "profile"}
	}
	return p.Scopes
}

func fluxOperatorValues(certs *Certificates, g *GitOps, state *gitOpsState) map[string]any {
	web := map[string]any{"enabled": false}
	values := map[string]any{
		installCRDsKey: true, "web": web,
		"resources": map[string]any{requestsKey: map[string]any{cpuKey: cpu10m}},
	}
	if !g.fluxWebOn(state) {
		return values
	}
	web["enabled"] = true
	web["configSecretName"] = fluxWebSecret
	tls, annotations := addonIngress(certs, fluxOperator, g.Hostname, g.TLSSecret)
	ingress := map[string]any{
		"enabled": true,
		"hosts":   []any{map[string]any{"host": g.Hostname, "paths": []any{map[string]any{"path": "/", "pathType": "Prefix"}}}},
		"tls":     []any{tls},
	}
	if annotations != nil {
		ingress["annotations"] = annotations
	}
	web[ingressKey] = ingress
	var envs []any
	if state.egress.on() {
		envs = state.egress.vars()
	}
	if state.provider != nil && state.provider.CertificateAuthority != "" {
		const dir = "/etc/kubehenge/oidc-ca"
		values["extraVolumes"] = []any{map[string]any{
			"name": "oidc-ca",
			"secret": map[string]any{
				"secretName": fluxWebSecret, "optional": true,
				"items": []any{map[string]any{"key": proxmoxCAKey, "path": proxmoxCAKey}},
			},
		}}
		values["extraVolumeMounts"] = []any{map[string]any{"name": "oidc-ca", "mountPath": dir, "readOnly": true}}
		envs = append(envs, map[string]any{"name": "SSL_CERT_DIR", valueKey: dir})
	}
	if envs != nil {
		values["extraEnvs"] = envs
	}
	return values
}

func fluxWebConfig(g *GitOps, p *OIDCProvider, secret string) ([]byte, error) {
	user := fmt.Sprintf("has(claims[%[1]q]) ? %[2]q + claims[%[1]q] : ''", p.usernameClaim(), prefix(p.UsernamePrefix))
	groups := fmt.Sprintf("has(claims[%[1]q]) ? claims[%[1]q].map(g, %[2]q + g) : []", p.groupsClaim(), prefix(p.GroupsPrefix))
	config, err := yaml.Marshal(map[string]any{
		apiVersionKey: "web.fluxcd.controlplane.io/v1",
		"kind":        "Config",
		"spec": map[string]any{
			"baseURL": "https://" + g.Hostname,
			"authentication": map[string]any{
				"type": "OAuth2",
				"oauth2": map[string]any{
					"provider":      "OIDC",
					"issuerURL":     p.IssuerURL,
					"clientID":      cmp.Or(g.SignIn.ClientID, p.ClientID),
					clientSecretKey: secret,
					"scopes":        append([]string{"openid"}, scopesOf(p)...),
					"impersonation": map[string]any{"username": user, "groups": groups},
				},
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("writing Flux's web configuration: %w", err)
	}
	return config, nil
}

func bootstrapObject(g *GitOps, fluxVersion string) *unstructured.Unstructured {
	if g.engine() == flux {
		sync := map[string]any{
			"kind": "GitRepository",
			urlKey: g.Repository.URL,
			"ref":  gitRef(g.Repository.Revision),
			"path": gitPath(g.Repository.Path),
		}
		if name := g.pullSecret(); name != "" {
			sync["pullSecret"] = name
		}
		return &unstructured.Unstructured{Object: map[string]any{
			apiVersionKey: fluxInstanceGVK.GroupVersion().String(),
			"kind":        fluxInstanceGVK.Kind,
			"metadata":    map[string]any{"name": fluxInstanceName, "namespace": fluxNamespace},
			"spec": map[string]any{
				"distribution": map[string]any{"version": fluxVersion, "registry": "ghcr.io/fluxcd"},
				"components":   []any{"source-controller", "kustomize-controller", "helm-controller", "notification-controller"},
				"cluster":      map[string]any{"type": kubernetesName, "size": "small", "networkPolicy": true, "multitenant": false, "domain": "cluster.local"},
				"kustomize":    map[string]any{"patches": []any{map[string]any{"target": map[string]any{"kind": deploymentKind}, "patch": fluxRequestsPatch}}},
				"sync":         sync,
			},
		}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: applicationGVK.GroupVersion().String(),
		"kind":        applicationGVK.Kind,
		"metadata":    map[string]any{"name": bootstrapApplication, "namespace": argoCDNamespace},
		"spec": map[string]any{
			"project": "default",
			"source": map[string]any{
				"repoURL":        g.Repository.URL,
				"targetRevision": targetRevision(g.Repository.Revision),
				"path":           gitPath(g.Repository.Path),
			},
			"destination": map[string]any{"server": "https://kubernetes.default.svc"},
			"syncPolicy": map[string]any{
				"automated": map[string]any{"prune": true, "selfHeal": true},
				"retry":     map[string]any{"limit": int64(-1)},
			},
		},
	}}
}

func solverPolicy() *unstructured.Unstructured {
	const solverPort = 8089
	return &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "networking.k8s.io/v1",
		"kind":        "NetworkPolicy",
		"metadata":    map[string]any{"name": fluxSolverPolicy, "namespace": fluxNamespace},
		"spec": map[string]any{
			"podSelector": map[string]any{matchLabelsKey: map[string]any{"acme.cert-manager.io/http01-solver": "true"}},
			"policyTypes": []any{"Ingress"},
			"ingress":     []any{map[string]any{"ports": []any{map[string]any{protocolKey: "TCP", "port": int64(solverPort)}}}},
		},
	}}
}

func (g *GitOps) pullSecret() string {
	switch g.auth() {
	case gitAuthKey, gitAuthToken:
		return fluxPullSecret
	case gitAuthExisting:
		return g.ExistingSecret
	}
	if g.Repository.CABundle != "" {
		return fluxPullSecret
	}
	return ""
}

func repositorySecret(g *GitOps, creds map[string][]byte) *corev1.Secret {
	if g.engine() == flux {
		return opaqueSecret(fluxNamespace, fluxPullSecret, nil, maps.Clone(creds))
	}
	data := map[string][]byte{"type": []byte("git"), urlKey: []byte(g.Repository.URL)}
	if key, ok := creds[identityKey]; ok {
		data["sshPrivateKey"] = key
	}
	for _, k := range []string{usernameKey, passwordKey} {
		if v, ok := creds[k]; ok {
			data[k] = v
		}
	}
	return opaqueSecret(argoCDNamespace, argoCDRepositorySecret, map[string]string{"argocd.argoproj.io/secret-type": "repository"}, data)
}

// Argo CD reads only Secrets labelled as its own.
func argoCDClientSecretObject(clientSecret []byte) *corev1.Secret {
	return opaqueSecret(argoCDNamespace, argoCDClientSecret, map[string]string{"app.kubernetes.io/part-of": argoCD},
		map[string][]byte{clientSecretKey: clientSecret})
}

func fluxWebSecretObject(config []byte, ca string) *corev1.Secret {
	data := map[string][]byte{"config.yaml": config}
	if ca != "" {
		data[proxmoxCAKey] = []byte(ca)
	}
	return opaqueSecret(fluxNamespace, fluxWebSecret, nil, data)
}

func opaqueSecret(namespace, name string, labels map[string]string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		APIVersion: "v1", Kind: secretKind,
		Namespace: namespace, Name: name, Labels: labels,
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
}
