package controller

import (
	"errors"
	"time"

	"github.com/floryn08/homelab-alm/internal/utils"
)

const (
	DefaultIssuerName      = "ca-issuer"
	DefaultIssuerKind      = "ClusterIssuer"
	DefaultEntrypoint      = "web"
	DefaultRequeueInterval = time.Hour

	ConditionReady = "Ready"

	ReasonReconciled          = "Reconciled"
	ReasonCertificateNotReady = "CertificateNotReady"
	ReasonVaultError          = "VaultError"
	ReasonInvalidDomain       = "InvalidDomain"
	ReasonOwnershipConflict   = "OwnershipConflict"
	ReasonReconcileError      = "ReconcileError"
)

// Options carries operator defaults and reconcile cadence. Zero values fall
// back to the documented defaults.
type Options struct {
	DefaultVaultPath  string
	DefaultIssuerName string
	DefaultIssuerKind string
	DefaultEntrypoint string
	RequeueAfter      time.Duration
}

func (o Options) withDefaults() Options {
	if o.DefaultVaultPath == "" {
		o.DefaultVaultPath = utils.DefaultVaultPath
	}
	if o.DefaultIssuerName == "" {
		o.DefaultIssuerName = DefaultIssuerName
	}
	if o.DefaultIssuerKind == "" {
		o.DefaultIssuerKind = DefaultIssuerKind
	}
	if o.DefaultEntrypoint == "" {
		o.DefaultEntrypoint = DefaultEntrypoint
	}
	if o.RequeueAfter == 0 {
		o.RequeueAfter = DefaultRequeueInterval
	}
	return o
}

// ErrVaultError marks a failure reading or resolving the domain from Vault.
var ErrVaultError = errors.New("vault error")

// ErrInvalidDomain marks a domain value returned from Vault that is not a
// valid DNS name.
var ErrInvalidDomain = errors.New("invalid domain")

// ErrOwnershipConflict marks an existing child resource that is not managed by
// the request being reconciled.
var ErrOwnershipConflict = errors.New("resource exists and is not managed by this request")

func conditionReason(err error) string {
	switch {
	case errors.Is(err, ErrInvalidDomain):
		return ReasonInvalidDomain
	case errors.Is(err, ErrOwnershipConflict):
		return ReasonOwnershipConflict
	case errors.Is(err, ErrVaultError), errors.Is(err, utils.ErrPathNotAllowed):
		return ReasonVaultError
	default:
		return ReasonReconcileError
	}
}
