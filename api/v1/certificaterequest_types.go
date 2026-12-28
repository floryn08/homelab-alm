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

package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// CertificateRequestSpec defines the desired state of CertificateRequest.
type CertificateRequestSpec struct {
	// The name of the Kubernetes secret to store the generated certificate
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	SecretName string `json:"secretName"`

	// The key used to fetch the domain from Vault at kv/data/domains
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	DomainKey string `json:"domainKey"`

	// The subdomain to prepend to the domain (optional)
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Subdomain string `json:"subdomain,omitempty"`

	// Vault path to read domain configuration from (optional; defaults to the
	// operator's --default-vault-path, normally kv/data/domains)
	VaultPath string `json:"vaultPath,omitempty"`

	// IssuerRef is a reference to the issuer for this certificate.
	// If not specified, defaults to 'ca-issuer' ClusterIssuer
	// +kubebuilder:validation:Optional
	// +kubebuilder:default="ca-issuer"
	IssuerName string `json:"issuerName,omitempty"`

	// IssuerKind is the kind of the issuer (Issuer or ClusterIssuer)
	// +kubebuilder:validation:Enum=Issuer;ClusterIssuer
	// +kubebuilder:default="ClusterIssuer"
	IssuerKind string `json:"issuerKind,omitempty"`
}

// CertificateRequestStatus defines the observed state of CertificateRequest.
type CertificateRequestStatus struct {
	// The computed fully qualified domain name (FQDN)
	FQDN string `json:"fqdn,omitempty"`

	// True when the generated Certificate is Ready
	Ready bool `json:"ready,omitempty"`

	// ObservedGeneration is the last generation reconciled
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest available observations of the request.
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="FQDN",type=string,JSONPath=`.status.fqdn`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// CertificateRequest is the Schema for the certificaterequests API.
type CertificateRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CertificateRequestSpec   `json:"spec,omitempty"`
	Status CertificateRequestStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// CertificateRequestList contains a list of CertificateRequest.
type CertificateRequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []CertificateRequest `json:"items"`
}
