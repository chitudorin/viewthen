// Package entitlements defines pluggable per-user feature and quota policies.
package entitlements

import "context"

const (
	defaultRSSDeniedMsg    = "Private RSS feed is not enabled for this account."
	defaultDigestDeniedMsg = "Daily email digest is not enabled for this account."
)

// UserInfo holds the minimal user attributes passed to an entitlement Policy.
type UserInfo struct {
	ID          int64
	Email       string
	DisplayName string
	Plan        string
}

// Entitlement describes the effective limits and feature flags for a user.
type Entitlement struct {
	PlanLabel       string
	IsPaid          bool
	ChannelCap      int
	CanUseRSS       bool
	CanUseDigest    bool
	JobPriority     int16
	RSSDeniedMsg    string
	DigestDeniedMsg string
	UpgradeURL      string
}

// Policy resolves the Entitlement for a user.
type Policy interface {
	ForUser(ctx context.Context, user UserInfo) Entitlement
}

// PolicyFunc is an adapter to allow the use of ordinary functions as Policy.
type PolicyFunc func(ctx context.Context, user UserInfo) Entitlement

// ForUser implements Policy.
func (f PolicyFunc) ForUser(ctx context.Context, user UserInfo) Entitlement {
	return f(ctx, user)
}

// UnlimitedPolicy returns the default open-source policy enabling RSS and digest
// with an optional channel cap (<= 0 means unlimited).
func UnlimitedPolicy(defaultCap int) Policy {
	if defaultCap < 0 {
		defaultCap = 0
	}
	return PolicyFunc(func(context.Context, UserInfo) Entitlement {
		return Entitlement{
			ChannelCap:   defaultCap,
			CanUseRSS:    true,
			CanUseDigest: true,
			JobPriority:  2,
		}
	})
}

// Resolve evaluates policy for user, falling back to UnlimitedPolicy(0) when policy
// is nil, normalizing JobPriority, and ensuring non-empty denied messages.
func Resolve(ctx context.Context, policy Policy, user UserInfo) Entitlement {
	if policy == nil {
		policy = UnlimitedPolicy(0)
	}
	ent := policy.ForUser(ctx, user)
	if ent.JobPriority != 1 && ent.JobPriority != 2 {
		ent.JobPriority = 2
	}
	if !ent.CanUseRSS && ent.RSSDeniedMsg == "" {
		ent.RSSDeniedMsg = defaultRSSDeniedMsg
	}
	if !ent.CanUseDigest && ent.DigestDeniedMsg == "" {
		ent.DigestDeniedMsg = defaultDigestDeniedMsg
	}
	return ent
}
