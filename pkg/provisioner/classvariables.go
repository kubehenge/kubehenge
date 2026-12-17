package provisioner

import (
	"context"
	"fmt"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/wait"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	capiadmission "sigs.k8s.io/cluster-api/core/webhooks/admission"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	DefaultClusterPath  = "/default-cluster"
	ValidateClusterPath = "/validate-cluster"
	ValidateMachinePath = "/validate-machine"
)

func AdmissionWebhooks(scheme *runtime.Scheme, hooks *Hooks, holds *AddressHolds) map[string]http.Handler {
	reader := hooks.Classes
	if reader == nil {
		reader = hooks.Reader
	}
	handlers := map[string]http.Handler{
		DefaultClusterPath:  admission.WithDefaulter(scheme, &ClusterDefaulter{Hooks: hooks}),
		ValidateClusterPath: admission.WithValidator(scheme, &ClusterAdmission{Hooks: hooks}),
		ValidateMachinePath: admission.WithValidator(scheme, &MachineAdmission{Hooks: hooks}),
		PlaceWorkerPath:     &admission.Webhook{Handler: &WorkerPlacement{Reader: reader}},
		ValidatePinsPath:    admission.WithValidator(scheme, &PinsAdmission{Hooks: hooks}),
	}
	if holds != nil {
		handlers[HoldAddressPath] = &admission.Webhook{Handler: holds}
	}
	return handlers
}

type ClusterAdmission struct {
	Hooks *Hooks
}

var _ admission.Validator[*clusterv1.Cluster] = &ClusterAdmission{}

func (a *ClusterAdmission) ValidateCreate(ctx context.Context, c *clusterv1.Cluster) (admission.Warnings, error) {
	return a.admit(ctx, nil, c)
}

func (a *ClusterAdmission) ValidateUpdate(ctx context.Context, old, c *clusterv1.Cluster) (admission.Warnings, error) {
	return a.admit(ctx, old, c)
}

func (a *ClusterAdmission) ValidateDelete(ctx context.Context, c *clusterv1.Cluster) (admission.Warnings, error) {
	return (&ClusterValidator{Hooks: a.Hooks}).ValidateDelete(ctx, c)
}

func (a *ClusterAdmission) admit(ctx context.Context, old, c *clusterv1.Cluster) (admission.Warnings, error) {
	classOf := a.Hooks.classOf(c)
	if err := a.checkVariablesOf(ctx, old, c, classOf); err != nil {
		return nil, err
	}
	return (&ClusterValidator{Hooks: a.Hooks}).validateOf(ctx, old, c, classOf)
}

func (a *ClusterAdmission) checkVariables(ctx context.Context, old, c *clusterv1.Cluster) error {
	return a.checkVariablesOf(ctx, old, c, a.Hooks.classOf(c))
}

func (a *ClusterAdmission) checkVariablesOf(ctx context.Context, old, c *clusterv1.Cluster, classOf classReader) error {
	if !Owns(c, a.Hooks.ClassNamespace) || !c.DeletionTimestamp.IsZero() {
		return nil
	}
	class, err := classOf(ctx)
	if err != nil || class == nil {
		return err
	}
	if errs := checkClassVariables(ctx, old, c, class); len(errs) > 0 {
		return apierrors.NewInvalid(clusterv1.GroupVersion.WithKind("Cluster").GroupKind(), c.Name, errs) //nolint:wrapcheck // made here, not passed on
	}
	return nil
}

// classReader gives a cluster's ClusterClass, or nil. Cluster API refuses a cluster of a class that
// does not exist, so such a cluster passes the checks.
type classReader func(ctx context.Context) (*clusterv1.ClusterClass, error)

// Cluster API's own webhook retries a class missing from its cache for this long.
const (
	classWait         = 2 * time.Second
	classPollInterval = 200 * time.Millisecond
)

func (h *Hooks) classOf(c *clusterv1.Cluster) classReader {
	var (
		class *clusterv1.ClusterClass
		err   error
		read  bool
	)
	return func(ctx context.Context) (*clusterv1.ClusterClass, error) {
		if !read {
			class, err = h.readClass(ctx, c)
			read = true
		}
		return class, err
	}
}

func (h *Hooks) readClass(ctx context.Context, c *clusterv1.Cluster) (*clusterv1.ClusterClass, error) {
	key := client.ObjectKey{Namespace: h.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}
	class := &clusterv1.ClusterClass{}
	var err error
	if h.Classes == nil {
		err = h.Reader.Get(ctx, key, class)
	} else {
		_ = wait.PollUntilContextTimeout(ctx, classPollInterval, classWait, true, func(ctx context.Context) (bool, error) {
			err = h.Classes.Get(ctx, key, class)
			return !apierrors.IsNotFound(err), nil
		})
	}
	if apierrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // a missing class is an answer, which classReader documents
	}
	if err != nil {
		return nil, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	return class, nil
}

func withInlineVariables(class *clusterv1.ClusterClass) *clusterv1.ClusterClass {
	inline := class.DeepCopy()
	inline.Status.Variables = make([]clusterv1.ClusterClassStatusVariable, 0, len(class.Spec.Variables))
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		inline.Status.Variables = append(inline.Status.Variables, clusterv1.ClusterClassStatusVariable{
			Name: v.Name,
			Definitions: []clusterv1.ClusterClassStatusVariableDefinition{{
				From: clusterv1.VariableDefinitionFromInline, Required: v.Required, Schema: v.Schema,
			}},
		})
	}
	return inline
}

// checkClassVariables checks variables with Cluster API's own code, which does so only once its
// ClusterClass controller has passed the class: until then it lets every cluster of the class through.
func checkClassVariables(ctx context.Context, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	inline := withInlineVariables(class)
	var was *clusterv1.Cluster
	if old != nil {
		was = old.DeepCopy()
		_ = capiadmission.DefaultVariables(was, inline)
	}
	return (&capiadmission.Cluster{}).DefaultAndValidateVariables(ctx, c.DeepCopy(), was, inline)
}
