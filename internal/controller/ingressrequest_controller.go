package controller

import (
	"context"
	"fmt"

	networkingv1 "github.com/floryn08/homelab-alm/api/v1"
	"github.com/floryn08/homelab-alm/internal/utils"
	traefikv1alpha1 "github.com/traefik/traefik/v3/pkg/provider/kubernetes/crd/traefikio/v1alpha1"
	"k8s.io/apimachinery/pkg/api/equality"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const routeKind = "Rule"

// IngressRequestReconciler reconciles an IngressRequest object.
type IngressRequestReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Vault   utils.DomainReader
	Options Options
}

// +kubebuilder:rbac:groups=networking.alm.homelab,resources=ingressrequests,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.alm.homelab,resources=ingressrequests/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=networking.alm.homelab,resources=ingressrequests/finalizers,verbs=update
// +kubebuilder:rbac:groups=traefik.io,resources=ingressroutes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=traefik.io,resources=middlewares,verbs=get;list;watch

func (r *IngressRequestReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	opts := r.Options.withDefaults()

	var ir networkingv1.IngressRequest
	if err := r.Get(ctx, req.NamespacedName, &ir); err != nil {
		if k8serrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "failed to get IngressRequest")
		return ctrl.Result{}, err
	}

	fqdn, _, err := r.resolveDomain(ctx, &ir, opts)
	if err != nil {
		logger.Error(err, "failed to resolve domain")
		r.updateErrorStatus(ctx, &ir, err)
		return ctrl.Result{}, err
	}

	route := r.buildIngressRoute(&ir, fqdn)
	if _, err := r.createOrUpdateIngressRoute(ctx, &ir, route); err != nil {
		logger.Error(err, "failed to create or update IngressRoute")
		r.updateErrorStatus(ctx, &ir, err)
		return ctrl.Result{}, err
	}

	logger.Info("Successfully reconciled IngressRoute", "fqdn", fqdn)
	return r.updateStatus(ctx, &ir, fqdn, true, ReasonReconciled, "IngressRoute reconciled")
}

func (r *IngressRequestReconciler) updateErrorStatus(ctx context.Context, ir *networkingv1.IngressRequest, reconcileErr error) {
	if _, err := r.updateStatus(ctx, ir, ir.Status.FQDN, false, conditionReason(reconcileErr), reconcileErr.Error()); err != nil {
		log.FromContext(ctx).Error(err, "failed to update error status")
	}
}

// resolveDomain fetches the domain from Vault and returns the validated FQDN.
func (r *IngressRequestReconciler) resolveDomain(ctx context.Context, ir *networkingv1.IngressRequest, opts Options) (string, string, error) {
	if r.Vault == nil {
		return "", "", fmt.Errorf("%w: vault reader is not configured", ErrVaultError)
	}

	vaultPath := ir.Spec.VaultPath
	if vaultPath == "" {
		vaultPath = opts.DefaultVaultPath
	}

	domain, err := r.Vault.ReadDomain(ctx, vaultPath, ir.Spec.DomainKey)
	if err != nil {
		return "", "", fmt.Errorf("%w: failed to get domain from Vault: %w", ErrVaultError, err)
	}
	if errs := validation.IsDNS1123Subdomain(domain); len(errs) > 0 {
		return "", "", fmt.Errorf("%w: Vault value for key %q at path %q is not a valid DNS name", ErrInvalidDomain, ir.Spec.DomainKey, vaultPath)
	}

	fqdn := fmt.Sprintf("%s.%s", ir.Spec.Subdomain, domain)
	if errs := validation.IsDNS1123Subdomain(fqdn); len(errs) > 0 {
		return "", "", fmt.Errorf("%w: computed FQDN for key %q at path %q is not a valid DNS name", ErrInvalidDomain, ir.Spec.DomainKey, vaultPath)
	}
	return fqdn, domain, nil
}

// buildIngressRoute constructs the desired IngressRoute resource.
func (r *IngressRequestReconciler) buildIngressRoute(ir *networkingv1.IngressRequest, fqdn string) *traefikv1alpha1.IngressRoute {
	opts := r.Options.withDefaults()

	entrypoints := ir.Spec.Entrypoints
	if len(entrypoints) == 0 {
		entrypoints = []string{opts.DefaultEntrypoint}
	}

	route := &traefikv1alpha1.IngressRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ir.Name,
			Namespace: ir.Namespace,
		},
		Spec: traefikv1alpha1.IngressRouteSpec{
			EntryPoints: entrypoints,
			Routes: []traefikv1alpha1.Route{
				{
					Match:       fmt.Sprintf("Host(`%s`)", fqdn),
					Kind:        routeKind,
					Services:    r.buildServices(ir),
					Middlewares: r.buildMiddlewares(ir),
				},
			},
		},
	}

	if ir.Spec.TLS != nil {
		route.Spec.TLS = r.buildTLSConfig(ir.Spec.TLS)
	}
	return route
}

// buildServices creates the service configuration for the IngressRoute.
func (r *IngressRequestReconciler) buildServices(ir *networkingv1.IngressRequest) []traefikv1alpha1.Service {
	return []traefikv1alpha1.Service{
		{
			LoadBalancerSpec: traefikv1alpha1.LoadBalancerSpec{
				Name: ir.Spec.ServiceName,
				Port: intstr.FromString(ir.Spec.ServicePort),
			},
		},
	}
}

// buildMiddlewares converts middleware references.
func (r *IngressRequestReconciler) buildMiddlewares(ir *networkingv1.IngressRequest) []traefikv1alpha1.MiddlewareRef {
	middlewares := make([]traefikv1alpha1.MiddlewareRef, 0, len(ir.Spec.Middlewares))
	for _, mw := range ir.Spec.Middlewares {
		middlewares = append(middlewares, traefikv1alpha1.MiddlewareRef{
			Name:      mw.Name,
			Namespace: mw.Namespace,
		})
	}
	return middlewares
}

// buildTLSConfig creates TLS configuration for the IngressRoute.
func (r *IngressRequestReconciler) buildTLSConfig(tlsSpec *networkingv1.IngressTLSConfig) *traefikv1alpha1.TLS {
	tlsConfig := &traefikv1alpha1.TLS{}
	if tlsSpec.SecretName != "" {
		tlsConfig.SecretName = tlsSpec.SecretName
	}
	if tlsSpec.CertResolver != "" {
		tlsConfig.CertResolver = tlsSpec.CertResolver
	}
	return tlsConfig
}

// createOrUpdateIngressRoute creates the IngressRoute or updates only the spec
// of an existing route owned by this request. Existing labels and annotations
// are preserved, and unowned resources are never adopted.
func (r *IngressRequestReconciler) createOrUpdateIngressRoute(ctx context.Context, ir *networkingv1.IngressRequest, desired *traefikv1alpha1.IngressRoute) (*traefikv1alpha1.IngressRoute, error) {
	logger := log.FromContext(ctx)

	var existing traefikv1alpha1.IngressRoute
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), &existing)
	if k8serrors.IsNotFound(err) {
		desired.Labels = ensureManagedLabels(desired.Labels, ir.Name)
		if err := ctrl.SetControllerReference(ir, desired, r.Scheme); err != nil {
			return nil, fmt.Errorf("failed to set controller reference on IngressRoute: %w", err)
		}
		if err := r.Create(ctx, desired); err != nil {
			return nil, fmt.Errorf("failed to create IngressRoute: %w", err)
		}
		logger.Info("Created IngressRoute", "name", desired.Name, "namespace", desired.Namespace)
		return desired, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get existing IngressRoute: %w", err)
	}

	if !metav1.IsControlledBy(&existing, ir) {
		return nil, fmt.Errorf("%w: IngressRoute %s/%s", ErrOwnershipConflict, existing.Namespace, existing.Name)
	}

	old := existing.DeepCopy()
	existing.Spec = desired.Spec
	existing.Labels = ensureManagedLabels(existing.Labels, ir.Name)
	if equality.Semantic.DeepEqual(old.Spec, existing.Spec) && equality.Semantic.DeepEqual(old.Labels, existing.Labels) {
		return &existing, nil
	}
	if err := r.Update(ctx, &existing); err != nil {
		return nil, fmt.Errorf("failed to update IngressRoute: %w", err)
	}
	logger.Info("Updated IngressRoute", "name", existing.Name, "namespace", existing.Namespace)
	return &existing, nil
}

// updateStatus updates the IngressRequest status only when it changes.
func (r *IngressRequestReconciler) updateStatus(ctx context.Context, ir *networkingv1.IngressRequest, fqdn string, ready bool, reason, message string) (ctrl.Result, error) {
	opts := r.Options.withDefaults()
	old := ir.DeepCopy()

	ir.Status.FQDN = fqdn
	ir.Status.Ready = ready
	ir.Status.ObservedGeneration = ir.Generation

	status := metav1.ConditionFalse
	if ready {
		status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&ir.Status.Conditions, metav1.Condition{
		Type:               ConditionReady,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: ir.Generation,
	})

	if equality.Semantic.DeepEqual(old.Status, ir.Status) {
		return ctrl.Result{RequeueAfter: opts.RequeueAfter}, nil
	}
	if err := r.Status().Update(ctx, ir); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to update status: %w", err)
	}
	return ctrl.Result{RequeueAfter: opts.RequeueAfter}, nil
}

func (r *IngressRequestReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&networkingv1.IngressRequest{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&traefikv1alpha1.IngressRoute{}).
		Named("ingressrequest").
		Complete(r)
}
