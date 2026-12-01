package ai

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hsa-app/internal/crypto"
	"hsa-app/internal/db"
)

func newStore(t *testing.T) (*Store, *sql.DB) {
	conn, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	db.Migrate(context.Background(), conn)
	keys, _ := crypto.Parse("1:" + crypto.NewKey())
	return &Store{DB: conn, Keys: keys, Now: func() time.Time { return time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC) }}, conn
}

func TestPrecedenceDatabaseOverEnvironment(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	t.Setenv("ANTHROPIC_API_KEY", "")
	if _, err := s.Resolve(ctx, ReadReceipt, Fast); !errors.Is(err, ErrNotConfigured) {
		t.Fatal("nothing configured")
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-env-key-0000000000")
	t.Setenv("ANTHROPIC_MODEL", "claude-opus-5-5")
	fast, _ := s.Resolve(ctx, ReadReceipt, Fast)
	strong, _ := s.Resolve(ctx, ReadReceipt, Strong)
	if fast.Source != "environment" || fast.Model != "claude-haiku-5-5" || strong.Model != "claude-opus-5-5" {
		t.Fatalf("%+v %+v", fast, strong)
	}
	key := "sk-db-key-1111111111"
	pid, err := s.SaveProvider(ctx, 0, ProviderInput{Name: "Mine", Kind: KindAnthropic, APIKey: &key}, "")
	if err != nil {
		t.Fatal(err)
	}
	s.SaveRoute(ctx, Route{Route: ReadReceipt, Policy: StrongOnly, StrongProvider: &pid, StrongModel: "claude-sonnet-5-5",
		StrongFallback: "off"}, "")
	strong, _ = s.Resolve(ctx, ReadReceipt, Strong)
	if strong.Source != "database" || strong.APIKey != key || strong.Model != "claude-sonnet-5-5" || strong.Fallback != "off" {
		t.Fatalf("%+v", strong)
	}
	if p, _ := s.Policy(ctx, ReadReceipt); p != StrongOnly {
		t.Fatal(p)
	}
	// The key is stored encrypted and shown only as its last four.
	var sealed string
	s.DB.QueryRow(`SELECT api_key_ciphertext FROM ai_providers`).Scan(&sealed)
	ps, _ := s.Providers(ctx)
	if sealed == key || ps[0].KeyLast4 != "1111" || !ps[0].HasKey {
		t.Fatalf("%q %+v", sealed, ps[0])
	}
}

func TestReencryptMovesToTheNewKey(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	k1, k2 := crypto.NewKey(), crypto.NewKey()
	s.Keys, _ = crypto.Parse("1:" + k1)
	key := "sk-db-key-1111111111"
	s.SaveProvider(ctx, 0, ProviderInput{Name: "A", Kind: KindAnthropic, APIKey: &key}, "")
	// Add key 2 alongside key 1, then re-seal everything with key 2.
	s.Keys, _ = crypto.Parse("1:" + k1 + ",2:" + k2)
	if n, err := s.Reencrypt(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := s.Reencrypt(ctx); n != 0 {
		t.Fatal("a second run has nothing to do")
	}
	// Retire key 1: the value still opens with key 2 alone.
	s.Keys, _ = crypto.Parse("2:" + k2)
	ps, _ := s.Providers(ctx)
	if got, err := s.providerKey(ps[0]); err != nil || got != key {
		t.Fatalf("%q %v", got, err)
	}
}

func TestFallbackRules(t *testing.T) {
	cases := map[[3]string]bool{
		{KindAnthropic, "claude-sonnet-5-5", "default"}:         true,
		{KindAnthropic, "claude-sonnet-5-5", "off"}:             true,
		{KindAnthropic, "claude-sonnet-5-5", "claude-sonnet-5"}: true,
		{KindAnthropic, "claude-sonnet-5-5", "claude-opus-5-5"}: false,
		{KindAnthropic, "claude-haiku-5-5", "claude-sonnet-5"}:  false,
		{KindOpenAI, "llava", "claude-sonnet-5"}:                false,
		{KindAnthropic, "claude-opus-5-5", "claude-opus-5-5"}:   false,
	}
	for c, ok := range cases {
		if got := FallbackProblem(c[0], c[1], c[2]) == ""; got != ok {
			t.Errorf("%v: ok=%v, problem %q", c, got, FallbackProblem(c[0], c[1], c[2]))
		}
	}
}

func TestPricing(t *testing.T) {
	if CostMicros(KindAnthropic, "claude-sonnet-5-5", 1_000_000, 100_000) != 2_000_000+1_000_000 {
		t.Fatal("sonnet")
	}
	if CostMicros(KindAnthropic, "claude-haiku-5-5", 200_000, 0) != 100_000 { // long-context price
		t.Fatal("haiku long context")
	}
	if CostMicros(KindAnthropic, "claude-typo", 1000, 1000) <= CostMicros(KindAnthropic, "claude-opus-5-5", 1000, 1000) {
		t.Fatal("unknown models are priced as the most expensive")
	}
	if CostMicros(KindOpenAI, "llava", 1_000_000, 1_000_000) != 0 {
		t.Fatal("local models cost nothing per token")
	}
}

func TestSpendLimits(t *testing.T) {
	ctx := context.Background()
	s, conn := newStore(t)
	conn.Exec(`INSERT INTO users (id, username, display_name, role, created_at) VALUES ('u1', 'u1', 'U', 'member', 'x')`)
	if err := s.CheckSpend(ctx, "u1"); err != nil {
		t.Fatal("nothing spent yet")
	}
	// $5.00 default: 2,500,000 output tokens of Sonnet = $25.
	s.Record(ctx, Call{UserID: "u1", Route: ReadReceipt, Tier: Fast, Kind: KindAnthropic, Model: "claude-sonnet-5-5",
		OK: true, OutputTokens: 600_000})
	if err := s.CheckSpend(ctx, "u1"); !errors.Is(err, ErrOverLimit) {
		t.Fatal("over the default limit")
	}
	s.SetUserLimit(ctx, "u1", 1000) // $10
	if err := s.CheckSpend(ctx, "u1"); err != nil {
		t.Fatal("their own higher limit applies")
	}
	u, _ := s.MonthUsage(ctx, "u1")
	if u.Calls != 1 || u.SpentUSD != 6 || u.LimitUSD != 10 || !u.OwnLimit {
		t.Fatalf("%+v", u)
	}
	// Last month's spending doesn't count.
	s.Now = func() time.Time { return time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC) }
	if u, _ := s.MonthUsage(ctx, "u1"); u.Calls != 0 {
		t.Fatal("new month")
	}
}
