package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectOutputsDropsSensitiveAndHonorsInclude(t *testing.T) {
	obs := map[string]Value{
		"app_role_arn":     {Data: "arn:aws:iam::111111111111:role/app"},
		"db/password":      {Sensitive: true},
		"Orders-Queue-URL": {Data: "https://sqs.us-east-1.amazonaws.com/111111111111/orders"},
	}
	out, skipped, err := selectOutputs(obs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out["db_password"]; ok {
		t.Fatal("sensitive value kept")
	}
	if len(skipped) != 1 || skipped[0] != "db_password" {
		t.Fatalf("skipped = %v", skipped)
	}
	if out["orders_queue_url"] == "" {
		t.Fatalf("key not normalized: %v", out)
	}

	out, _, _ = selectOutputs(obs, []string{"app_role_arn"})
	if len(out) != 1 {
		t.Fatalf("include ignored: %v", out)
	}
}

func TestSelectOutputsRejectsKeyCollision(t *testing.T) {
	obs := map[string]Value{"a/b": {Data: "1"}, "a-b": {Data: "2"}}
	if _, _, err := selectOutputs(obs, nil); err == nil {
		t.Fatal("expected collision error")
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	o := map[string]string{"b": "2", "a": "1", "c": "3"}
	first, _ := render("dev-app", "dev-app", o)
	for i := 0; i < 20; i++ {
		again, _ := render("dev-app", "dev-app", map[string]string{"c": "3", "a": "1", "b": "2"})
		if !bytes.Equal(first, again) {
			t.Fatal("render not deterministic")
		}
	}
	if !strings.Contains(string(first), "configSchema: "+factSchema) {
		t.Fatalf("missing schema:\n%s", first)
	}
	back, err := parseOutputs(first)
	if err != nil || back["a"] != "1" || len(back) != 3 {
		t.Fatalf("round trip: %v %v", back, err)
	}
}

func TestDiffKeysHasNoValues(t *testing.T) {
	d := diffKeys(map[string]string{"x": "old-secretish", "gone": "v"}, map[string]string{"x": "new", "new": "v"})
	if d != "gone removed, new added, x changed" {
		t.Fatalf("diff = %q", d)
	}
	if strings.Contains(d, "secretish") {
		t.Fatal("value leaked into description")
	}
}

func TestLooksSecret(t *testing.T) {
	safe := []string{
		"arn:aws:iam::111111111111:role/app",
		"prod.abc123.us-east-1.rds.amazonaws.com",
		"https://sqs.us-east-1.amazonaws.com/111111111111/orders",
		"subnet-0abc1234def567890",
		"Z0123456789ABCDEFGHIJ",
		"vpc-0123456789abcdef0",
	}
	for _, v := range safe {
		if r := looksSecret(v); r != "" {
			t.Errorf("%q flagged as %s", v, r)
		}
	}
	secret := []string{
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE...",
		"AKIAIOSFODNN7EXAMPLE",
		"postgres://app:hunter2@db.internal:5432/app",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
	for _, v := range secret {
		if looksSecret(v) == "" {
			t.Errorf("%q not flagged", v)
		}
	}
}

func TestTombstoneKeepsRemovedKeysAsPlaceholder(t *testing.T) {
	prev := map[string]string{"arn": "arn:aws:iam::1:role/a", "url": "https://x", "old": placeholder}
	cur := map[string]string{"url": "https://x"}
	tombstone(prev, cur)
	if cur["arn"] != placeholder || cur["old"] != placeholder || cur["url"] != "https://x" {
		t.Fatalf("tombstone = %v", cur)
	}
	if d := diffKeys(prev, cur); d != "arn removed" {
		t.Fatalf("diff = %q", d)
	}
	if d := diffKeys(cur, map[string]string{"arn": "arn:aws:iam::1:role/b", "url": "https://x", "old": placeholder}); d != "arn restored" {
		t.Fatalf("diff = %q", d)
	}
	if countLive(cur) != 1 {
		t.Fatalf("countLive = %d", countLive(cur))
	}
}
