package entitlements

import (
	"context"
	"testing"
)

func TestUnlimitedPolicyAndResolveDefaults(t *testing.T) {
	ctx := context.Background()
	user := UserInfo{ID: 1, Email: "a@example.com", Plan: "free"}

	ent := Resolve(ctx, nil, user)
	if ent.PlanLabel != "" || ent.IsPaid || ent.ChannelCap != 0 || !ent.CanUseRSS || !ent.CanUseDigest || ent.JobPriority != 2 || ent.UpgradeURL != "" {
		t.Fatalf("Resolve(nil) = %+v, unexpected fields", ent)
	}

	capped := Resolve(ctx, UnlimitedPolicy(25), user)
	if capped.ChannelCap != 25 || !capped.CanUseRSS || !capped.CanUseDigest || capped.JobPriority != 2 {
		t.Fatalf("Resolve(UnlimitedPolicy(25)) = %+v", capped)
	}

	neg := Resolve(ctx, UnlimitedPolicy(-5), user)
	if neg.ChannelCap != 0 {
		t.Fatalf("UnlimitedPolicy(-5) ChannelCap = %d, want 0", neg.ChannelCap)
	}
}

func TestResolveNormalizationAndFallbackMessages(t *testing.T) {
	ctx := context.Background()
	policy := PolicyFunc(func(_ context.Context, u UserInfo) Entitlement {
		return Entitlement{
			PlanLabel:    "Starter",
			IsPaid:       false,
			ChannelCap:   20,
			CanUseRSS:    false,
			CanUseDigest: false,
			JobPriority:  99,
			UpgradeURL:   "/billing",
		}
	})

	ent := Resolve(ctx, policy, UserInfo{ID: 7, Plan: "free"})
	if ent.JobPriority != 2 {
		t.Fatalf("JobPriority = %d, want normalized 2", ent.JobPriority)
	}
	if ent.RSSDeniedMsg != defaultRSSDeniedMsg {
		t.Fatalf("RSSDeniedMsg = %q, want default %q", ent.RSSDeniedMsg, defaultRSSDeniedMsg)
	}
	if ent.DigestDeniedMsg != defaultDigestDeniedMsg {
		t.Fatalf("DigestDeniedMsg = %q, want default %q", ent.DigestDeniedMsg, defaultDigestDeniedMsg)
	}

	custom := Resolve(ctx, PolicyFunc(func(context.Context, UserInfo) Entitlement {
		return Entitlement{
			CanUseRSS:       false,
			CanUseDigest:    false,
			JobPriority:     1,
			RSSDeniedMsg:    "Custom RSS message",
			DigestDeniedMsg: "Custom Digest message",
		}
	}), UserInfo{ID: 8})
	if custom.JobPriority != 1 || custom.RSSDeniedMsg != "Custom RSS message" || custom.DigestDeniedMsg != "Custom Digest message" {
		t.Fatalf("custom Resolve() = %+v", custom)
	}
}
