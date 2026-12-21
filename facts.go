package main

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	factToolchain = "AppConfig/YAML"
	factSchema    = "cloudfactsbot.example/v1alpha1"
	labelSource   = "cloudfactsbot.example/source"
	// placeholder is ConfigHub's sentinel for a value known to be missing.
	placeholder = "confighubplaceholder"
)

// Value is one observed output. Sensitive values are dropped before a
// document is built; the flag exists so a source can say so explicitly.
type Value struct {
	Data      string
	Sensitive bool
}

// factDoc is the fact unit's data. Field order is the rendered order.
type factDoc struct {
	ConfigHub struct {
		ConfigSchema string `yaml:"configSchema"`
		ConfigName   string `yaml:"configName"`
	} `yaml:"configHub"`
	Outputs map[string]string `yaml:"outputs"`
}

var keyClean = regexp.MustCompile(`[^a-z0-9_]+`)

// normalizeKey turns a source key (an SSM name relative to the prefix, a
// Terraform output name) into a map key that a link path can name without
// escaping: lowercase, [a-z0-9_] only.
func normalizeKey(k string) string {
	k = strings.ToLower(strings.Trim(k, "/"))
	k = keyClean.ReplaceAllString(k, "_")
	return strings.Trim(k, "_")
}

// selectOutputs applies the sensitivity rule and the include allowlist, and
// normalizes keys. It returns the kept outputs and the keys it skipped as
// sensitive (names only, for logging).
func selectOutputs(observed map[string]Value, include []string) (map[string]string, []string, error) {
	allow := map[string]bool{}
	for _, k := range include {
		allow[normalizeKey(k)] = true
	}
	out := map[string]string{}
	var skipped []string
	for raw, v := range observed {
		k := normalizeKey(raw)
		if k == "" {
			continue
		}
		if len(allow) > 0 && !allow[k] {
			continue
		}
		if v.Sensitive {
			skipped = append(skipped, k)
			continue
		}
		if prev, dup := out[k]; dup && prev != v.Data {
			return nil, nil, fmt.Errorf("two source keys normalize to %q", k)
		}
		out[k] = v.Data
	}
	sort.Strings(skipped)
	return out, skipped, nil
}

// render produces the fact unit's bytes. The output is deterministic (yaml.v3
// sorts map keys), so unchanged facts render identical bytes.
func render(sourceID, configName string, outputs map[string]string) ([]byte, error) {
	var d factDoc
	d.ConfigHub.ConfigSchema = factSchema
	d.ConfigHub.ConfigName = configName
	d.Outputs = outputs
	if d.Outputs == nil {
		d.Outputs = map[string]string{}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	body := buf.Bytes()
	header := fmt.Sprintf("# Observed by cloudfactsbot from source %s.\n"+
		"# Do not edit: the next observation overwrites this unit. Link to it instead.\n", sourceID)
	return append([]byte(header), body...), nil
}

// parseOutputs reads the outputs back out of a stored fact unit.
func parseOutputs(data []byte) (map[string]string, error) {
	var d factDoc
	if err := yaml.Unmarshal(data, &d); err != nil {
		return nil, err
	}
	if d.Outputs == nil {
		d.Outputs = map[string]string{}
	}
	return d.Outputs, nil
}

// diffKeys names what moved between two output sets, for the revision
// description. It never includes values.
func diffKeys(old, cur map[string]string) string {
	var parts []string
	keys := map[string]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range cur {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		o, inOld := old[k]
		c, inCur := cur[k]
		switch {
		case !inOld:
			parts = append(parts, k+" added")
		case !inCur:
			parts = append(parts, k+" removed")
		case c == placeholder && o != placeholder:
			parts = append(parts, k+" removed")
		case o == placeholder && c != placeholder:
			parts = append(parts, k+" restored")
		case o != c:
			parts = append(parts, k+" changed")
		}
	}
	return strings.Join(parts, ", ")
}

var (
	pemBlock     = regexp.MustCompile(`-----BEGIN [A-Z ]+-----`)
	awsAccessKey = regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)
	urlUserinfo  = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`)
	opaqueToken  = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{32,}$`)
)

// looksSecret is the backstop behind source-level sensitivity: a value that
// matches a credential shape is refused even if the source called it plain.
// It returns a reason, or "" when the value looks safe.
func looksSecret(v string) string {
	switch {
	case pemBlock.MatchString(v):
		return "PEM block"
	case awsAccessKey.MatchString(v):
		return "AWS access key ID"
	case urlUserinfo.MatchString(v):
		return "URL with embedded credentials"
	case opaqueToken.MatchString(v) && entropy(v) >= 4.0:
		return "high-entropy token"
	}
	return ""
}

// entropy is Shannon entropy in bits per character.
func entropy(s string) float64 {
	counts := map[rune]int{}
	for _, r := range s {
		counts[r]++
	}
	n := float64(len([]rune(s)))
	var h float64
	for _, c := range counts {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

// screen runs looksSecret over every output and returns the offending keys
// with reasons. Any hit aborts the write for the whole source.
func screen(outputs map[string]string) []string {
	var hits []string
	for k, v := range outputs {
		if r := looksSecret(v); r != "" {
			hits = append(hits, k+" ("+r+")")
		}
	}
	sort.Strings(hits)
	return hits
}

// tombstone keeps every key the unit already holds that the source no longer
// reports, with the placeholder as its value.
func tombstone(previous, outputs map[string]string) {
	for k := range previous {
		if _, ok := outputs[k]; !ok {
			outputs[k] = placeholder
		}
	}
}

// countLive counts outputs that hold a real value.
func countLive(outputs map[string]string) int {
	n := 0
	for _, v := range outputs {
		if v != placeholder {
			n++
		}
	}
	return n
}
