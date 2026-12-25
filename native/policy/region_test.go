package policy

import (
	"strings"
	"testing"
)

func TestRegionLabels(t *testing.T) {
	for code, names := range map[string][]string{
		"US": {"US", "route · us01", "USA-02", "US_3", "① 美國", "美国专线", "洛杉矶", "洛杉磯", "Los Angeles", "LAX2", "New_York", "SFO", "Salt Lake City", "United States"},
		"HK": {"港线 HK", "Hong Kong", "中国香港", "CN2 GIA HK01"},
		"TW": {"臺灣", "台湾", "Taiwan"}, "SG": {"SG 3", "Singapore"}, "JP": {"日本", "tokyo-1"},
		"RU": {"RUSSIA"}, "GB": {"UK-2", "London"}, "DE": {"法兰克福"}, "ID": {"印度尼西亚"},
		"IN": {"IN01", "India"}, "IT": {"IT-02"}, "LA": {"老挝", "🇱🇦"}, "KP": {"North Korea"},
		"NZ": {"New Zealand"}, "CA": {"US relay · 🇨🇦"}, "AX": {"🇦🇽"}, "ZW": {"🇿🇼"},
		"": {"", "🇦", "🇿🇿", "unassigned", "LA", "LA-01", "GB", "500GB", "100 GB / month", "IN / TO / IT", "CN2 GIA",
			"AI · Netflix · ChatGPT · 2x", "Premium 1.5倍率", "bonus", "BUSINESS", "USAGE", "AUStralian", "JapanExtra"},
	} {
		for _, name := range names {
			if got := Region(name); got != code {
				t.Errorf("Region(%q) = %q, want %q", name, got, code)
			}
		}
	}
}

func TestRegionTable(t *testing.T) {
	for line := range strings.Lines(strings.TrimSpace(regionLabels)) {
		names := strings.Fields(line)
		if got := Region(names[1]); got != names[0] {
			t.Errorf("Region(%q) = %q, want %q", names[1], got, names[0])
		}
	}
	seen := map[string]bool{}
	for _, code := range strings.Fields(flagCodes) {
		flag := strings.Map(func(r rune) rune { return r - 'A' + '🇦' }, code)
		if Region(flag) != code || seen[code] {
			t.Fatal("invalid or duplicate region code", code)
		}
		seen[code] = true
	}
	if len(seen) != 249 {
		t.Fatal("incomplete region flag set")
	}
}
