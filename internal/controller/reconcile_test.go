package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	networkingv1 "github.com/floryn08/homelab-alm/api/v1"
	traefikv1alpha1 "github.com/traefik/traefik/v3/pkg/provider/kubernetes/crd/traefikio/v1alpha1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type fakeDomainReader struct {
	domain   string
	err      error
	calls    int
	lastPath string
	lastKey  string
}

func (f *fakeDomainReader) ReadDomain(_ context.Context, path, key string) (string, error) {
	f.calls++
	f.lastPath = path
	f.lastKey = key
	return f.domain, f.err
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := networkingv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := certmanagerv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := traefikv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func newTestClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(newTestScheme(t)).
		WithStatusSubresource(
			&networkingv1.CertificateRequest{},
			&networkingv1.IngressRequest{},
			&certmanagerv1.Certificate{},
			&traefikv1alpha1.IngressRoute{},
		).
		WithObjects(objects...).
		Build()
}

func certificateRequestObject() *networkingv1.CertificateRequest {
	return &networkingv1.CertificateRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "web-cert",
			Namespace:  testNamespace,
			Generation: 1,
		},
		Spec: networkingv1.CertificateRequestSpec{
			SecretName: testSecretName,
			DomainKey:  testDomainKey,
			Subdomain:  testWebSubdomain,
		},
	}
}

func ingressRequestObject() *networkingv1.IngressRequest {
	return &networkingv1.IngressRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name:       testWebSubdomain,
			Namespace:  testNamespace,
			Generation: 1,
		},
		Spec: networkingv1.IngressRequestSpec{
			Subdomain:   testWebSubdomain,
			ServiceName: testServiceName,
			ServicePort: "80",
			DomainKey:   testDomainKey,
		},
	}
}

func getReadyCondition(t *testing.T, conditions []metav1.Condition) metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(conditions, ConditionReady)
	if condition == nil {
		t.Fatalf("condition %q not found", ConditionReady)
	}
	return *condition
}

func TestCertificateRequestReconcileBecomesReady(t *testing.T) {
	ctx := context.Background()
	cr := certificateRequestObject()
	cl := newTestClient(t, cr)
	reader := &fakeDomainReader{domain: testDomain}
	reconciler := &CertificateRequestReconciler{
		Client:  cl,
		Scheme:  cl.Scheme(),
		Vault:   reader,
		Options: Options{RequeueAfter: 30 * time.Minute},
	}

	result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.RequeueAfter != 30*time.Minute {
		t.Fatalf("RequeueAfter = %v, want 30m", result.RequeueAfter)
	}
	if reader.lastPath != "kv/data/domains" || reader.lastKey != testDomainKey {
		t.Fatalf("Vault lookup = %q/%q", reader.lastPath, reader.lastKey)
	}

	var cert certmanagerv1.Certificate
	if err := cl.Get(ctx, types.NamespacedName{Name: testWebCertName, Namespace: testNamespace}, &cert); err != nil {
		t.Fatalf("get Certificate: %v", err)
	}
	if cert.Spec.CommonName != testWebFQDN {
		t.Errorf("CommonName = %q", cert.Spec.CommonName)
	}
	if len(cert.Spec.DNSNames) != 1 || cert.Spec.DNSNames[0] != testWebFQDN {
		t.Errorf("DNSNames = %v", cert.Spec.DNSNames)
	}
	if cert.Spec.IssuerRef.Name != DefaultIssuerName || cert.Spec.IssuerRef.Kind != DefaultIssuerKind {
		t.Errorf("IssuerRef = %+v", cert.Spec.IssuerRef)
	}
	if cert.Spec.Subject == nil || len(cert.Spec.Subject.Organizations) != 1 || cert.Spec.Subject.Organizations[0] != testDomain {
		t.Errorf("Subject = %+v", cert.Spec.Subject)
	}
	if len(cert.OwnerReferences) != 1 || cert.OwnerReferences[0].Name != cr.Name || cert.OwnerReferences[0].Controller == nil || !*cert.OwnerReferences[0].Controller {
		t.Errorf("OwnerReferences = %+v", cert.OwnerReferences)
	}
	if cert.Labels["app.kubernetes.io/managed-by"] != testManagedBy {
		t.Errorf("managed-by label = %q", cert.Labels["app.kubernetes.io/managed-by"])
	}

	var stored networkingv1.CertificateRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.FQDN != testWebFQDN || stored.Status.Ready || stored.Status.ObservedGeneration != 1 {
		t.Errorf("status = %+v", stored.Status)
	}
	condition := getReadyCondition(t, stored.Status.Conditions)
	if condition.Status != metav1.ConditionFalse || condition.Reason != ReasonCertificateNotReady || condition.ObservedGeneration != 1 {
		t.Errorf("Ready condition = %+v", condition)
	}

	// Simulate cert-manager marking the Certificate Ready.
	cert.Status.Conditions = []certmanagerv1.CertificateCondition{{
		Type:   certmanagerv1.CertificateConditionReady,
		Status: cmmeta.ConditionTrue,
		Reason: ConditionReady,
	}}
	if err := cl.Status().Update(ctx, &cert); err != nil {
		t.Fatalf("update Certificate status: %v", err)
	}

	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}}); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if err := cl.Get(ctx, types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if !stored.Status.Ready {
		t.Errorf("Ready = false, want true")
	}
	condition = getReadyCondition(t, stored.Status.Conditions)
	if condition.Status != metav1.ConditionTrue || condition.Reason != ReasonReconciled {
		t.Errorf("Ready condition = %+v", condition)
	}
}

func TestCertificateRequestReconcileVaultError(t *testing.T) {
	ctx := context.Background()
	cr := certificateRequestObject()
	cl := newTestClient(t, cr)
	reader := &fakeDomainReader{err: errors.New("vault unavailable")}
	reconciler := &CertificateRequestReconciler{Client: cl, Scheme: cl.Scheme(), Vault: reader}

	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}}); err == nil {
		t.Fatal("expected reconcile error")
	}

	var stored networkingv1.CertificateRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.Ready {
		t.Error("Ready = true on Vault error")
	}
	condition := getReadyCondition(t, stored.Status.Conditions)
	if condition.Status != metav1.ConditionFalse || condition.Reason != ReasonVaultError {
		t.Errorf("Ready condition = %+v", condition)
	}
	var cert certmanagerv1.Certificate
	err := cl.Get(ctx, types.NamespacedName{Name: testWebCertName, Namespace: testNamespace}, &cert)
	if !k8serrors.IsNotFound(err) {
		t.Errorf("Certificate should not exist, err = %v", err)
	}
}

func TestCertificateRequestReconcileInvalidDomain(t *testing.T) {
	ctx := context.Background()
	cr := certificateRequestObject()
	cl := newTestClient(t, cr)
	reader := &fakeDomainReader{domain: "Not A Domain!"}
	reconciler := &CertificateRequestReconciler{Client: cl, Scheme: cl.Scheme(), Vault: reader}

	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}})
	if err == nil || !errors.Is(err, ErrInvalidDomain) {
		t.Fatalf("error = %v, want ErrInvalidDomain", err)
	}

	var stored networkingv1.CertificateRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, &stored); err != nil {
		t.Fatal(err)
	}
	condition := getReadyCondition(t, stored.Status.Conditions)
	if condition.Reason != ReasonInvalidDomain {
		t.Errorf("condition = %+v", condition)
	}
	if strings.Contains(condition.Message, "Not A Domain!") {
		t.Errorf("condition message leaked the domain value: %q", condition.Message)
	}
}

func TestCertificateRequestRefusesUnmanagedCertificate(t *testing.T) {
	ctx := context.Background()
	cr := certificateRequestObject()
	foreign := &certmanagerv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{Name: testWebCertName, Namespace: testNamespace},
		Spec:       certmanagerv1.CertificateSpec{SecretName: "do-not-touch"},
	}
	cl := newTestClient(t, cr, foreign)
	reconciler := &CertificateRequestReconciler{
		Client: cl,
		Scheme: cl.Scheme(),
		Vault:  &fakeDomainReader{domain: testDomain},
	}

	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}})
	if err == nil || !errors.Is(err, ErrOwnershipConflict) {
		t.Fatalf("error = %v, want ErrOwnershipConflict", err)
	}

	var stored certmanagerv1.Certificate
	if err := cl.Get(ctx, types.NamespacedName{Name: foreign.Name, Namespace: testNamespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.SecretName != "do-not-touch" {
		t.Errorf("foreign Certificate was modified: SecretName = %q", stored.Spec.SecretName)
	}
	if len(stored.OwnerReferences) != 0 {
		t.Errorf("foreign Certificate was adopted: %+v", stored.OwnerReferences)
	}
	var crStored networkingv1.CertificateRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, &crStored); err != nil {
		t.Fatal(err)
	}
	condition := getReadyCondition(t, crStored.Status.Conditions)
	if condition.Reason != ReasonOwnershipConflict {
		t.Errorf("condition = %+v", condition)
	}
}

func TestCertificateRequestPreservesMetadataAndSkipsNoop(t *testing.T) {
	ctx := context.Background()
	cr := certificateRequestObject()
	cl := newTestClient(t, cr)
	reconciler := &CertificateRequestReconciler{
		Client: cl,
		Scheme: cl.Scheme(),
		Vault:  &fakeDomainReader{domain: testDomain},
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}}
	if _, err := reconciler.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}

	var cert certmanagerv1.Certificate
	key := types.NamespacedName{Name: testWebCertName, Namespace: testNamespace}
	if err := cl.Get(ctx, key, &cert); err != nil {
		t.Fatal(err)
	}
	if cert.Annotations == nil {
		cert.Annotations = map[string]string{}
	}
	cert.Annotations["example.com/keep"] = "yes"
	if cert.Labels == nil {
		cert.Labels = map[string]string{}
	}
	cert.Labels["example.com/custom"] = "keep"
	if err := cl.Update(ctx, &cert); err != nil {
		t.Fatal(err)
	}
	rv := cert.ResourceVersion

	if _, err := reconciler.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, key, &cert); err != nil {
		t.Fatal(err)
	}
	if cert.Annotations["example.com/keep"] != "yes" {
		t.Errorf("annotation was lost: %v", cert.Annotations)
	}
	if cert.Labels["example.com/custom"] != "keep" {
		t.Errorf("custom label was lost: %v", cert.Labels)
	}
	if cert.ResourceVersion != rv {
		t.Errorf("unchanged Certificate was updated: resourceVersion %s -> %s", rv, cert.ResourceVersion)
	}
}

func TestIngressRequestReconcile(t *testing.T) {
	ctx := context.Background()
	ir := ingressRequestObject()
	cl := newTestClient(t, ir)
	reader := &fakeDomainReader{domain: testDomain}
	reconciler := &IngressRequestReconciler{
		Client:  cl,
		Scheme:  cl.Scheme(),
		Vault:   reader,
		Options: Options{RequeueAfter: 15 * time.Minute},
	}

	result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.RequeueAfter != 15*time.Minute {
		t.Errorf("RequeueAfter = %v", result.RequeueAfter)
	}

	var route traefikv1alpha1.IngressRoute
	if err := cl.Get(ctx, types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}, &route); err != nil {
		t.Fatalf("get IngressRoute: %v", err)
	}
	if len(route.Spec.Routes) != 1 || route.Spec.Routes[0].Match != testWebMatch {
		t.Errorf("routes = %+v", route.Spec.Routes)
	}
	if len(route.Spec.EntryPoints) != 1 || route.Spec.EntryPoints[0] != DefaultEntrypoint {
		t.Errorf("entrypoints = %+v", route.Spec.EntryPoints)
	}
	if len(route.OwnerReferences) != 1 || route.OwnerReferences[0].Name != ir.Name {
		t.Errorf("OwnerReferences = %+v", route.OwnerReferences)
	}

	var stored networkingv1.IngressRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.FQDN != testWebFQDN || !stored.Status.Ready || stored.Status.ObservedGeneration != 1 {
		t.Errorf("status = %+v", stored.Status)
	}
	condition := getReadyCondition(t, stored.Status.Conditions)
	if condition.Status != metav1.ConditionTrue || condition.Reason != ReasonReconciled {
		t.Errorf("condition = %+v", condition)
	}
}

func TestIngressRequestRefusesUnmanagedRoute(t *testing.T) {
	ctx := context.Background()
	ir := ingressRequestObject()
	foreign := &traefikv1alpha1.IngressRoute{
		ObjectMeta: metav1.ObjectMeta{Name: ir.Name, Namespace: testNamespace},
		Spec: traefikv1alpha1.IngressRouteSpec{
			EntryPoints: []string{"web"},
			Routes:      []traefikv1alpha1.Route{{Match: testOtherMatch, Kind: routeKind}},
		},
	}
	cl := newTestClient(t, ir, foreign)
	reconciler := &IngressRequestReconciler{
		Client: cl,
		Scheme: cl.Scheme(),
		Vault:  &fakeDomainReader{domain: testDomain},
	}
	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}})
	if err == nil || !errors.Is(err, ErrOwnershipConflict) {
		t.Fatalf("error = %v, want ErrOwnershipConflict", err)
	}
	var stored traefikv1alpha1.IngressRoute
	if err := cl.Get(ctx, types.NamespacedName{Name: ir.Name, Namespace: testNamespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Routes[0].Match != testOtherMatch {
		t.Errorf("foreign route was modified: %+v", stored.Spec.Routes)
	}
	if len(stored.OwnerReferences) != 0 {
		t.Errorf("foreign route was adopted: %+v", stored.OwnerReferences)
	}
}

func TestIngressRequestVaultError(t *testing.T) {
	ctx := context.Background()
	ir := ingressRequestObject()
	cl := newTestClient(t, ir)
	reconciler := &IngressRequestReconciler{
		Client: cl,
		Scheme: cl.Scheme(),
		Vault:  &fakeDomainReader{err: errors.New("vault denied")},
	}
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}}); err == nil {
		t.Fatal("expected error")
	}
	var stored networkingv1.IngressRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.Ready {
		t.Error("Ready = true on Vault error")
	}
	condition := getReadyCondition(t, stored.Status.Conditions)
	if condition.Reason != ReasonVaultError {
		t.Errorf("condition = %+v", condition)
	}
	var route traefikv1alpha1.IngressRoute
	err := cl.Get(ctx, types.NamespacedName{Name: ir.Name, Namespace: ir.Namespace}, &route)
	if !k8serrors.IsNotFound(err) {
		t.Errorf("IngressRoute should not exist, err = %v", err)
	}
}

func TestCertificateReadyRequiresCurrentGeneration(t *testing.T) {
	certificate := func(generation, observedGeneration int64, status cmmeta.ConditionStatus) *certmanagerv1.Certificate {
		cert := &certmanagerv1.Certificate{ObjectMeta: metav1.ObjectMeta{Generation: generation}}
		if status != "" {
			cert.Status.Conditions = []certmanagerv1.CertificateCondition{{
				Type:               certmanagerv1.CertificateConditionReady,
				Status:             status,
				Reason:             "Ready",
				ObservedGeneration: observedGeneration,
			}}
		}
		return cert
	}
	tests := []struct {
		name string
		cert *certmanagerv1.Certificate
		want bool
	}{
		{name: "no conditions", cert: certificate(2, 0, ""), want: false},
		{name: "stale observed generation", cert: certificate(2, 1, cmmeta.ConditionTrue), want: false},
		{name: "current observed generation", cert: certificate(2, 2, cmmeta.ConditionTrue), want: true},
		{name: "legacy zero observed generation", cert: certificate(2, 0, cmmeta.ConditionTrue), want: true},
		{name: "not ready", cert: certificate(2, 2, cmmeta.ConditionFalse), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := certificateReady(tt.cert); got != tt.want {
				t.Errorf("certificateReady() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCertificateRequestNotReadyAfterSpecChange(t *testing.T) {
	ctx := context.Background()
	cr := certificateRequestObject()
	cr.UID = types.UID("cr-uid")
	cert := &certmanagerv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{
			Name:       testWebCertName,
			Namespace:  testNamespace,
			Generation: 1,
			Labels: map[string]string{
				"app.kubernetes.io/name":       testManagedBy,
				"app.kubernetes.io/managed-by": testManagedBy,
				"app.kubernetes.io/instance":   cr.Name,
			},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cr, networkingv1.GroupVersion.WithKind("CertificateRequest"))},
		},
		Spec: certmanagerv1.CertificateSpec{
			SecretName:           testSecretName,
			RevisionHistoryLimit: int32Ptr(1),
			IssuerRef:            cmmeta.IssuerReference{Name: DefaultIssuerName, Kind: DefaultIssuerKind},
			CommonName:           testWebFQDN,
			DNSNames:             []string{testWebFQDN},
			Subject: &certmanagerv1.X509Subject{
				Organizations:       []string{testDomain},
				OrganizationalUnits: []string{testNamespace},
			},
		},
	}
	cl := newTestClient(t, cr, cert)
	cert.Status.Conditions = []certmanagerv1.CertificateCondition{{
		Type:               certmanagerv1.CertificateConditionReady,
		Status:             cmmeta.ConditionTrue,
		Reason:             "Ready",
		ObservedGeneration: 1,
	}}
	if err := cl.Status().Update(ctx, cert); err != nil {
		t.Fatalf("set initial Certificate status: %v", err)
	}

	// Change the desired Certificate spec (issuer) while the old Ready
	// condition still describes generation 1.
	cr.Spec.IssuerName = testCustomIssuer
	if err := cl.Update(ctx, cr); err != nil {
		t.Fatalf("update CertificateRequest spec: %v", err)
	}
	reconciler := &CertificateRequestReconciler{
		Client: cl,
		Scheme: cl.Scheme(),
		Vault:  &fakeDomainReader{domain: testDomain},
	}
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	var storedCR networkingv1.CertificateRequest
	if err := cl.Get(ctx, types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, &storedCR); err != nil {
		t.Fatal(err)
	}
	if storedCR.Status.Ready {
		t.Errorf("Ready = true from a stale Certificate condition after spec change")
	}
	condition := getReadyCondition(t, storedCR.Status.Conditions)
	if condition.Status != metav1.ConditionFalse || condition.Reason != ReasonCertificateNotReady {
		t.Errorf("condition = %+v", condition)
	}

	var storedCert certmanagerv1.Certificate
	if err := cl.Get(ctx, types.NamespacedName{Name: testWebCertName, Namespace: testNamespace}, &storedCert); err != nil {
		t.Fatal(err)
	}
	if storedCert.Spec.IssuerRef.Name != testCustomIssuer {
		t.Errorf("Certificate issuerRef.Name = %q, want custom-issuer", storedCert.Spec.IssuerRef.Name)
	}
}

func TestOptionsDefaultsAndCustomValues(t *testing.T) {
	opts := Options{}.withDefaults()
	if opts.DefaultVaultPath != "kv/data/domains" || opts.DefaultIssuerName != "ca-issuer" || opts.DefaultEntrypoint != "web" || opts.RequeueAfter != time.Hour {
		t.Errorf("default options = %+v", opts)
	}
	ctx := context.Background()
	cr := certificateRequestObject()
	cl := newTestClient(t, cr)
	reader := &fakeDomainReader{domain: testDomain}
	reconciler := &CertificateRequestReconciler{
		Client: cl,
		Scheme: cl.Scheme(),
		Vault:  reader,
		Options: Options{
			DefaultVaultPath:  "kv/data/custom",
			DefaultIssuerName: testCustomIssuer,
			DefaultIssuerKind: testIssuerKind,
			RequeueAfter:      time.Minute,
		},
	}
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}}); err != nil {
		t.Fatal(err)
	}
	if reader.lastPath != "kv/data/custom" {
		t.Errorf("vault path = %q", reader.lastPath)
	}
	var cert certmanagerv1.Certificate
	if err := cl.Get(ctx, types.NamespacedName{Name: testWebCertName, Namespace: testNamespace}, &cert); err != nil {
		t.Fatal(err)
	}
	if cert.Spec.IssuerRef.Name != testCustomIssuer || cert.Spec.IssuerRef.Kind != testIssuerKind {
		t.Errorf("issuerRef = %+v", cert.Spec.IssuerRef)
	}
}
