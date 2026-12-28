/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	networkingv1 "github.com/floryn08/homelab-alm/api/v1"
	"github.com/floryn08/homelab-alm/internal/utils"
	"k8s.io/apimachinery/pkg/api/equality"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// CertificateRequestReconciler reconciles a CertificateRequest object.
type CertificateRequestReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Vault   utils.DomainReader
	Options Options
}

// +kubebuilder:rbac:groups=networking.alm.homelab,resources=certificaterequests,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.alm.homelab,resources=certificaterequests/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=networking.alm.homelab,resources=certificaterequests/finalizers,verbs=update
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete

func (r *CertificateRequestReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	opts := r.Options.withDefaults()

	var cr networkingv1.CertificateRequest
	if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
		if k8serrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "failed to get CertificateRequest")
		return ctrl.Result{}, err
	}

	fqdn, baseDomain, err := r.resolveDomain(ctx, &cr, opts)
	if err != nil {
		logger.Error(err, "failed to resolve domain")
		r.updateErrorStatus(ctx, &cr, err)
		return ctrl.Result{}, err
	}

	if len(cr.Name)+len("-certificate") > 253 {
		err := fmt.Errorf("certificate name %q exceeds 253 characters", cr.Name+"-certificate")
		logger.Error(err, "invalid Certificate name")
		r.updateErrorStatus(ctx, &cr, err)
		return ctrl.Result{}, err
	}

	cert := r.buildCertificate(&cr, fqdn, baseDomain)
	cert, specChanged, err := r.createOrUpdateCertificate(ctx, &cr, cert)
	if err != nil {
		logger.Error(err, "failed to create or update Certificate")
		r.updateErrorStatus(ctx, &cr, err)
		return ctrl.Result{}, err
	}

	if !specChanged && certificateReady(cert) {
		logger.Info("Successfully reconciled Certificate", "fqdn", fqdn)
		return r.updateStatus(ctx, &cr, fqdn, true, ReasonReconciled, "Certificate is Ready")
	}

	message := "Waiting for cert-manager Certificate to become Ready"
	logger.Info("Reconciled Certificate", "fqdn", fqdn, "ready", false)
	return r.updateStatus(ctx, &cr, fqdn, false, ReasonCertificateNotReady, message)
}

func (r *CertificateRequestReconciler) updateErrorStatus(ctx context.Context, cr *networkingv1.CertificateRequest, reconcileErr error) {
	if _, err := r.updateStatus(ctx, cr, cr.Status.FQDN, false, conditionReason(reconcileErr), reconcileErr.Error()); err != nil {
		log.FromContext(ctx).Error(err, "failed to update error status")
	}
}

// resolveDomain fetches the domain from Vault and validates the resulting DNS
// names. It returns the FQDN and the base domain.
func (r *CertificateRequestReconciler) resolveDomain(ctx context.Context, cr *networkingv1.CertificateRequest, opts Options) (string, string, error) {
	if r.Vault == nil {
		return "", "", fmt.Errorf("%w: vault reader is not configured", ErrVaultError)
	}

	vaultPath := cr.Spec.VaultPath
	if vaultPath == "" {
		vaultPath = opts.DefaultVaultPath
	}

	domain, err := r.Vault.ReadDomain(ctx, vaultPath, cr.Spec.DomainKey)
	if err != nil {
		return "", "", fmt.Errorf("%w: failed to get domain from Vault: %w", ErrVaultError, err)
	}
	if errs := validation.IsDNS1123Subdomain(domain); len(errs) > 0 {
		return "", "", fmt.Errorf("%w: Vault value for key %q at path %q is not a valid DNS name", ErrInvalidDomain, cr.Spec.DomainKey, vaultPath)
	}

	fqdn := domain
	if cr.Spec.Subdomain != "" {
		fqdn = fmt.Sprintf("%s.%s", cr.Spec.Subdomain, domain)
	}
	if errs := validation.IsDNS1123Subdomain(fqdn); len(errs) > 0 {
		return "", "", fmt.Errorf("%w: computed FQDN for key %q at path %q is not a valid DNS name", ErrInvalidDomain, cr.Spec.DomainKey, vaultPath)
	}
	return fqdn, domain, nil
}

// buildCertificate constructs the desired Certificate resource. The base
// domain is passed separately to avoid fragile string slicing of the FQDN.
func (r *CertificateRequestReconciler) buildCertificate(cr *networkingv1.CertificateRequest, fqdn, baseDomain string) *certmanagerv1.Certificate {
	opts := r.Options.withDefaults()

	issuerName := cr.Spec.IssuerName
	if issuerName == "" {
		issuerName = opts.DefaultIssuerName
	}

	issuerKind := cr.Spec.IssuerKind
	if issuerKind == "" {
		issuerKind = opts.DefaultIssuerKind
	}

	if baseDomain == "" {
		baseDomain = fqdn
	}

	return &certmanagerv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cr.Name + "-certificate",
			Namespace: cr.Namespace,
		},
		Spec: certmanagerv1.CertificateSpec{
			SecretName:           cr.Spec.SecretName,
			RevisionHistoryLimit: int32Ptr(1),
			IssuerRef: cmmeta.IssuerReference{
				Name: issuerName,
				Kind: issuerKind,
			},
			CommonName: fqdn,
			DNSNames:   []string{fqdn},
			Subject: &certmanagerv1.X509Subject{
				Organizations:       []string{baseDomain},
				OrganizationalUnits: []string{cr.Namespace},
			},
		},
	}
}

// createOrUpdateCertificate creates the Certificate or updates only the spec
// of an existing Certificate owned by this request. Existing labels and
// annotations are preserved, and unowned resources are never adopted. The
// boolean reports whether the desired spec changed in this reconcile.
func (r *CertificateRequestReconciler) createOrUpdateCertificate(ctx context.Context, cr *networkingv1.CertificateRequest, desired *certmanagerv1.Certificate) (*certmanagerv1.Certificate, bool, error) {
	logger := log.FromContext(ctx)

	var existing certmanagerv1.Certificate
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), &existing)
	if k8serrors.IsNotFound(err) {
		desired.Labels = ensureManagedLabels(desired.Labels, cr.Name)
		if err := ctrl.SetControllerReference(cr, desired, r.Scheme); err != nil {
			return nil, false, fmt.Errorf("failed to set controller reference on Certificate: %w", err)
		}
		if err := r.Create(ctx, desired); err != nil {
			return nil, false, fmt.Errorf("failed to create Certificate: %w", err)
		}
		logger.Info("Created Certificate", "name", desired.Name, "namespace", desired.Namespace)
		return desired, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to get existing Certificate: %w", err)
	}

	if !metav1.IsControlledBy(&existing, cr) {
		return nil, false, fmt.Errorf("%w: Certificate %s/%s", ErrOwnershipConflict, existing.Namespace, existing.Name)
	}

	old := existing.DeepCopy()
	existing.Spec = desired.Spec
	existing.Labels = ensureManagedLabels(existing.Labels, cr.Name)
	specChanged := !equality.Semantic.DeepEqual(old.Spec, existing.Spec)
	if !specChanged && equality.Semantic.DeepEqual(old.Labels, existing.Labels) {
		return &existing, false, nil
	}
	if err := r.Update(ctx, &existing); err != nil {
		return nil, false, fmt.Errorf("failed to update Certificate: %w", err)
	}
	logger.Info("Updated Certificate", "name", existing.Name, "namespace", existing.Namespace)
	return &existing, specChanged, nil
}

func certificateReady(cert *certmanagerv1.Certificate) bool {
	for _, condition := range cert.Status.Conditions {
		if condition.Type == certmanagerv1.CertificateConditionReady && condition.Status == cmmeta.ConditionTrue {
			// cert-manager sets ObservedGeneration on Ready conditions. A
			// condition from an older generation is stale and cannot mark a
			// changed Certificate spec Ready. ObservedGeneration==0 is allowed
			// for older cert-manager versions that omitted it.
			if condition.ObservedGeneration == 0 || condition.ObservedGeneration == cert.Generation {
				return true
			}
			return false
		}
	}
	return false
}

func ensureManagedLabels(labels map[string]string, requestName string) map[string]string {
	if labels == nil {
		labels = make(map[string]string)
	}
	labels["app.kubernetes.io/name"] = "homelab-alm"
	labels["app.kubernetes.io/managed-by"] = "homelab-alm"
	labels["app.kubernetes.io/instance"] = requestName
	return labels
}

// updateStatus updates the CertificateRequest status only when it changes.
func (r *CertificateRequestReconciler) updateStatus(ctx context.Context, cr *networkingv1.CertificateRequest, fqdn string, ready bool, reason, message string) (ctrl.Result, error) {
	opts := r.Options.withDefaults()
	old := cr.DeepCopy()

	cr.Status.FQDN = fqdn
	cr.Status.Ready = ready
	cr.Status.ObservedGeneration = cr.Generation

	status := metav1.ConditionFalse
	if ready {
		status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
		Type:               ConditionReady,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: cr.Generation,
	})

	if equality.Semantic.DeepEqual(old.Status, cr.Status) {
		return ctrl.Result{RequeueAfter: opts.RequeueAfter}, nil
	}
	if err := r.Status().Update(ctx, cr); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to update status: %w", err)
	}
	return ctrl.Result{RequeueAfter: opts.RequeueAfter}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *CertificateRequestReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&networkingv1.CertificateRequest{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&certmanagerv1.Certificate{}).
		Named("certificaterequest").
		Complete(r)
}

func int32Ptr(i int32) *int32 {
	return &i
}
