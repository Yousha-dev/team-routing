package main

import (
	"testing"
	"time"
)

func credentialStorage(token, expired string) []byte {
	return []byte(`{"type":"claude","access_token":"` + token + `","expired":"` + expired + `"}`)
}

func TestCredentialForReadsTokenDigestAndExpiry(t *testing.T) {
	c := credentialFor(quotaAccount{Provider: "claude", Storage: credentialStorage("secret-token", "2026-11-29T17:16:44+02:00")})
	if c.Fingerprint == "" || c.Fingerprint == "secret-token" {
		t.Fatalf("fingerprint %q", c.Fingerprint)
	}
	if want, _ := time.Parse(time.RFC3339, "2026-11-29T17:16:44+02:00"); !c.Expires.Equal(want) {
		t.Fatalf("expires %v", c.Expires)
	}
	if other := credentialFor(quotaAccount{Provider: "claude", Storage: credentialStorage("other-token", "")}); other.Fingerprint == c.Fingerprint || !other.Expires.IsZero() {
		t.Fatal("different token or missing expiry not distinguished")
	}
	fromMetadata := credentialFor(quotaAccount{Provider: "claude", Metadata: map[string]any{"access_token": "secret-token", "expired": "2026-11-29T17:16:44+02:00"}})
	if fromMetadata != (quotaCredential{}) {
		t.Fatal("credential taken from metadata, which the quota read does not send")
	}
}

func TestExpiredCredentialSkipsReadWithoutFailure(t *testing.T) {
	now := time.Date(2026, 11, 29, 9, 15, 0, 0, time.UTC)
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	calls := 0
	fetch := func() (snapshot, error) { calls++; return fixtureQuota(), nil }
	expired := quotaCredential{Fingerprint: "old", Expires: now.Add(-time.Hour)}
	if _, e := q.getWithCredential("a", expired, time.Minute, fetch); e == nil {
		t.Fatal("skipped read produced quota")
	}
	entry := q.Entries["a"]
	if calls != 0 || entry.Failures != 0 {
		t.Fatalf("calls=%d failures=%d", calls, entry.Failures)
	}
	if got := entry.Next.Sub(now); got != expiredCredentialRetry {
		t.Fatalf("retry in %v", got)
	}
	now = now.Add(10 * time.Second)
	q.getWithCredential("a", expired, time.Minute, fetch)
	if calls != 0 {
		t.Fatal("expired token retried before its short delay")
	}
	fresh := quotaCredential{Fingerprint: "new", Expires: now.Add(8 * time.Hour)}
	now = now.Add(expiredCredentialRetry)
	if _, e := q.getWithCredential("a", fresh, time.Minute, fetch); e != nil || calls != 1 {
		t.Fatalf("refreshed token not read: calls=%d err=%v", calls, e)
	}
	if entry.Message != "" || entry.Failures != 0 {
		t.Fatal("successful read left skip state behind")
	}
}

func TestExpiredCredentialDoesNotDisturbFreshReading(t *testing.T) {
	now := time.Now()
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	calls := 0
	fetch := func() (snapshot, error) { calls++; return fixtureQuota(), nil }
	q.getWithCredential("a", quotaCredential{Fingerprint: "t", Expires: now.Add(time.Hour)}, 5*time.Minute, fetch)
	now = now.Add(time.Minute)
	if _, e := q.getWithCredential("a", quotaCredential{Fingerprint: "t", Expires: now.Add(-time.Second)}, 5*time.Minute, fetch); e != nil || calls != 1 {
		t.Fatalf("fresh reading lost: calls=%d err=%v", calls, e)
	}
	if q.Entries["a"].Message != "" {
		t.Fatal("expiry message set while reading was still fresh")
	}
}

func TestRejectedCredentialBackoffEndsWhenTokenChanges(t *testing.T) {
	now := time.Now()
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	calls := 0
	rejected := func() (snapshot, error) { calls++; return snapshot{}, &quotaProblem{Code: 401} }
	old := quotaCredential{Fingerprint: "old", Expires: now.Add(time.Hour)}
	q.getWithCredential("a", old, time.Minute, rejected)
	if calls != 1 || q.Entries["a"].RejectedCredential != "old" {
		t.Fatal("rejected credential not recorded")
	}
	now = now.Add(time.Minute)
	q.getWithCredential("a", old, time.Minute, rejected)
	if calls != 1 {
		t.Fatal("same rejected token bypassed the 15-minute backoff")
	}
	ok := func() (snapshot, error) { calls++; return fixtureQuota(), nil }
	refreshed := quotaCredential{Fingerprint: "new", Expires: now.Add(8 * time.Hour)}
	if _, e := q.getWithCredential("a", refreshed, time.Minute, ok); e != nil || calls != 2 {
		t.Fatalf("new token waited out old backoff: calls=%d err=%v", calls, e)
	}
	entry := q.Entries["a"]
	if entry.Failures != 0 || entry.RejectedCredential != "" {
		t.Fatal("success did not clear rejection state")
	}
}

func TestRejectedCredentialWithUnknownTokenKeepsBackoff(t *testing.T) {
	now := time.Now()
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	calls := 0
	rejected := func() (snapshot, error) { calls++; return snapshot{}, &quotaProblem{Code: 403} }
	q.getWithCredential("a", quotaCredential{Fingerprint: "old"}, time.Minute, rejected)
	now = now.Add(time.Minute)
	q.getWithCredential("a", quotaCredential{}, time.Minute, rejected)
	q.get("a", time.Minute, rejected)
	if calls != 1 {
		t.Fatal("unknown credential bypassed backoff")
	}
}

func TestRejectedCredentialSurvivesRestart(t *testing.T) {
	now := time.Now()
	path := t.TempDir() + "/cache.json"
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Path: path, Now: func() time.Time { return now }}
	q.getWithCredential("a", quotaCredential{Fingerprint: "old"}, time.Minute, func() (snapshot, error) { return snapshot{}, &quotaProblem{Code: 401} })
	reloaded := &quotaCache{Entries: map[string]*quotaEntry{}, Path: path, Now: func() time.Time { return now.Add(time.Minute) }}
	calls := 0
	reloaded.getWithCredential("a", quotaCredential{Fingerprint: "new"}, time.Minute, func() (snapshot, error) { calls++; return fixtureQuota(), nil })
	if calls != 1 {
		t.Fatal("rejection fingerprint lost across restart")
	}
}

// Replays a host restart after the token expired while the machine was off:
// the old token is expired at boot and the host refreshes it shortly after.
func TestColdStartRecoversSoonAfterHostRefresh(t *testing.T) {
	boot := time.Date(2026, 11, 29, 7, 13, 0, 0, time.UTC)
	now := boot
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	old := quotaCredential{Fingerprint: "old", Expires: boot.Add(-2 * time.Hour)}
	credential := old
	fetch := func() (snapshot, error) {
		if credential.Fingerprint == old.Fingerprint {
			return snapshot{}, &quotaProblem{Code: 401}
		}
		return fixtureQuota(), nil
	}
	refresh := boot.Add(3*time.Minute + 44*time.Second)
	var recovered time.Time
	for now = boot; now.Before(boot.Add(20 * time.Minute)); now = now.Add(5 * time.Second) {
		if !now.Before(refresh) {
			credential = quotaCredential{Fingerprint: "new", Expires: refresh.Add(8 * time.Hour)}
		}
		if _, e := q.getWithCredential("a", credential, 5*time.Minute, fetch); e == nil && recovered.IsZero() {
			recovered = now
		}
	}
	if recovered.IsZero() || recovered.Sub(refresh) > expiredCredentialRetry {
		t.Fatalf("recovered %v after refresh", recovered.Sub(refresh))
	}
	if q.Entries["a"].Failures != 0 {
		t.Fatal("expired token counted as a failure")
	}
}

func TestExpiredCredentialSurfacesRejectionAfterGrace(t *testing.T) {
	now := time.Now()
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	calls := 0
	rejected := func() (snapshot, error) { calls++; return snapshot{}, &quotaProblem{Code: 401} }
	stuck := quotaCredential{Fingerprint: "old", Expires: now.Add(-time.Hour)}
	start := now
	for ; now.Sub(start) < expiredCredentialGrace; now = now.Add(expiredCredentialRetry) {
		q.getWithCredential("a", stuck, time.Minute, rejected)
	}
	if calls != 0 {
		t.Fatalf("read %d times during grace", calls)
	}
	q.getWithCredential("a", stuck, time.Minute, rejected)
	entry := q.Entries["a"]
	if calls != 1 || entry.Failures != 1 || entry.Message != "Quota authentication rejected; check account sign-in." {
		t.Fatalf("never-refreshed token hidden: calls=%d failures=%d message=%q", calls, entry.Failures, entry.Message)
	}
	if got := entry.Next.Sub(now); got != 15*time.Minute {
		t.Fatalf("rejection backoff %v", got)
	}
}

func TestExpiredCredentialGraceRestartsAfterValidToken(t *testing.T) {
	now := time.Now()
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	calls := 0
	fetch := func() (snapshot, error) { calls++; return fixtureQuota(), nil }
	q.getWithCredential("a", quotaCredential{Fingerprint: "one", Expires: now.Add(-time.Second)}, time.Minute, fetch)
	now = now.Add(expiredCredentialRetry)
	q.getWithCredential("a", quotaCredential{Fingerprint: "two", Expires: now.Add(time.Hour)}, time.Minute, fetch)
	if calls != 1 {
		t.Fatal("valid token not read")
	}
	now = now.Add(2 * time.Hour)
	q.getWithCredential("a", quotaCredential{Fingerprint: "two", Expires: now.Add(-time.Second)}, time.Minute, fetch)
	if calls != 1 {
		t.Fatal("old grace period carried over to a later expiry")
	}
}

func TestExpiredSkipKeepsSignInMessage(t *testing.T) {
	now := time.Now()
	q := &quotaCache{Entries: map[string]*quotaEntry{}, Now: func() time.Time { return now }}
	stuck := quotaCredential{Fingerprint: "old", Expires: now.Add(-time.Hour)}
	q.getWithCredential("a", quotaCredential{Fingerprint: "old"}, time.Minute, func() (snapshot, error) { return snapshot{}, &quotaProblem{Code: 401} })
	now = now.Add(16 * time.Minute)
	q.getWithCredential("a", stuck, time.Minute, func() (snapshot, error) { t.Fatal("read during grace"); return snapshot{}, nil })
	if got := q.Entries["a"].Message; got != "Quota authentication rejected; check account sign-in." {
		t.Fatalf("message %q", got)
	}
}
