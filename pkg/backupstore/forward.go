package backupstore

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/streaming/pkg/httpstream"

	"github.com/kubehenge/kubehenge/pkg/podforward"
)

const ForwardBase = "http://" + Service

const containerPort = 8080

// A store's pod lost with its node leaves the stream open with nothing on it.
const forwardIdle = 2 * time.Minute

// Forward reaches the store by port-forward, which arrives inside the pod's own network namespace, so the store's NetworkPolicy admits the controller's pods alone.
type Forward struct {
	Kube kubernetes.Interface
	Dial func(ctx context.Context, pod string) (httpstream.Connection, error)
	Idle time.Duration
}

func NewForward(cfg *rest.Config, kube kubernetes.Interface) *Forward {
	return &Forward{Kube: kube, Dial: func(_ context.Context, pod string) (httpstream.Connection, error) {
		return podforward.Dial(cfg, Namespace, pod)
	}}
}

func (f *Forward) HTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return f.dialStore(ctx) },
		DisableKeepAlives: true,
	}}
}

func (f *Forward) readyPod(ctx context.Context) (string, error) {
	slices, err := f.Kube.DiscoveryV1().EndpointSlices(Namespace).List(ctx, metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=" + Service})
	if err != nil {
		return "", fmt.Errorf("finding the backup store's pod: %w", err)
	}
	for i := range slices.Items {
		for _, e := range slices.Items[i].Endpoints {
			if e.TargetRef != nil && e.TargetRef.Kind == "Pod" && e.Conditions.Ready != nil && *e.Conditions.Ready {
				return e.TargetRef.Name, nil
			}
		}
	}
	return "", errors.New("the backup store has no ready pod")
}

func (f *Forward) dialStore(ctx context.Context) (net.Conn, error) {
	pod, err := f.readyPod(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := f.Dial(ctx, pod)
	if err != nil {
		return nil, err
	}
	idle := f.Idle
	if idle == 0 {
		idle = forwardIdle
	}
	return podforward.Port(conn, pod, containerPort, idle) //nolint:wrapcheck // Port names the pod
}
