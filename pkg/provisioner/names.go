// Package provisioner gives each workload cluster its own Proxmox VE pool, user and token.
package provisioner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	maxUserID     = 64
	userRealm     = "@pve"
	userDigestLen = 16
	maxVMName     = 63
)

var poolSegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type Names struct {
	Pool        string
	User        string
	Token       string
	VolumeOwner string
}

func (n Names) VolumeHolders() string {
	return strings.TrimSuffix(n.VolumeOwner, volumeOwnerSuffix) + "-copies"
}

const MaxWorkloadPool = maxUserID - len(userRealm) - 1 - userDigestLen

// Proxmox VE nests pools three deep. Each cluster's pool takes the last level.
const maxWorkloadPoolDepth = 2

func ValidWorkloadPool(pool string) error {
	if len(pool) > MaxWorkloadPool {
		return fmt.Errorf("workload pool %q is %d characters; at most %d, since the clusters' Proxmox VE user IDs are limited to %d", pool, len(pool), MaxWorkloadPool, maxUserID)
	}
	segments := strings.Split(pool, "/")
	if len(segments) > maxWorkloadPoolDepth {
		return fmt.Errorf("workload pool %q is nested %d deep; Proxmox VE leaves room for the clusters' pools under at most %d", pool, len(segments), maxWorkloadPoolDepth)
	}
	for _, s := range segments {
		if !poolSegment.MatchString(s) {
			return fmt.Errorf("workload pool %q is not a Proxmox VE pool name", pool)
		}
	}
	return nil
}

const InterfaceNamespace = "clusters"

var clusterNamespace = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func ValidExtraNamespace(namespace string) error {
	switch {
	case !clusterNamespace.MatchString(namespace):
		return fmt.Errorf("%q is not a namespace name: lowercase letters, digits and dashes, at most 63", namespace)
	case namespace == InterfaceNamespace:
		return fmt.Errorf("%s is the interface's own namespace already", namespace)
	case namespace == metav1.NamespaceDefault || namespace == "cert-manager" || strings.HasPrefix(namespace, "kube-") || strings.HasSuffix(namespace, "-system"):
		return fmt.Errorf("%s holds Kubernetes', the providers' or Kubehenge's own objects", namespace)
	}
	return nil
}

func NamesFor(workloadPool, namespace, name string) (Names, error) {
	if err := ValidWorkloadPool(workloadPool); err != nil {
		return Names{}, err
	}
	if !poolSegment.MatchString(namespace) || !poolSegment.MatchString(name) {
		return Names{}, fmt.Errorf("cluster %s/%s: name holds characters a Proxmox VE pool cannot", namespace, name)
	}
	id := namespace + "." + name
	sum := sha256.Sum256([]byte(id))
	digest := hex.EncodeToString(sum[:])
	// A user name holds no "/", which a nested workload pool does. "~" stands in for it: Proxmox VE
	// allows it in a user name but not in a pool's.
	prefix := strings.ReplaceAll(workloadPool, "/", "~")
	user := prefix + "." + id
	if len(user)+len(userRealm) > maxUserID {
		user = prefix + "." + digest[:userDigestLen]
	}
	if len(user)+len(userRealm) > maxUserID || !userName.MatchString(user) {
		return Names{}, fmt.Errorf("workload pool %q cannot name the clusters' Proxmox VE users", workloadPool)
	}
	suffix := "-" + digest[:8] + volumeOwnerSuffix
	return Names{
		Pool:        workloadPool + "/" + id,
		User:        user + userRealm,
		Token:       "cluster",
		VolumeOwner: name[:min(len(name), maxVMName-len(suffix))] + suffix,
	}, nil
}

const volumeOwnerSuffix = "-volumes"

var userName = regexp.MustCompile(`^[^\s:/]+$`)

func (n Names) TokenID() string {
	return n.User + "!" + n.Token
}
