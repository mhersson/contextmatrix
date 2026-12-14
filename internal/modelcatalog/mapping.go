package modelcatalog

import (
	"regexp"
	"strings"
)

// snapshotKey is the name a dated snapshot and the model it is a snapshot
// of share: lowercased, vendor prefix dropped, dots normalised to dashes,
// trailing date tokens removed. Effort suffixes stay, so
// gpt-5.4-2026-03-05 meets gpt-5.4 but sonar never meets sonar-reasoning.
// Rate uses it to price the dated name a gateway echoes for a served model.
func snapshotKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))

	// Strip a Bedrock-echoed vendor prefix and version suffix so the
	// existing pipeline sees the bare model name. Matches only the full
	// <vendor>.<model>-v<digits>:<digits> form.
	if m := bedrockEchoed.FindStringSubmatch(s); m != nil {
		s = m[2]
	}

	if _, name, found := strings.Cut(s, "/"); found {
		s = name
	}

	if s == "" {
		return ""
	}

	segs := strings.Split(strings.ReplaceAll(s, ".", "-"), "-")

	for {
		rest, ok := stripDate(segs)
		if !ok {
			break
		}

		segs = rest
	}

	return strings.Join(segs, "-")
}

// bedrockEchoed matches a Bedrock model id echoed by a gateway:
// <vendor>.<model>-v<major>:<minor>. The version suffix sits after the
// date token, so the existing trailing-date strip alone cannot reach the key.
var bedrockEchoed = regexp.MustCompile(`^([a-z0-9]+)\.(.+)-v[0-9]+:[0-9]+$`)

// dateToken matches the trailing date shapes gateways and vendors use, joined by
// dashes: MMDD or YYYYMMDD, MM-DD, MM-YYYY, YYYY-MM-DD, and a month name
// with a two- or four-digit year. Anchored, so every digit group must have
// exactly its length ("4-20" is a version, "001" a revision, "40k" a size),
// and every four-digit year must start with 20, so a version followed by an
// MMDD snapshot ("grok-4-20-0309": "20-0309") is not read as MM-YYYY.
var dateToken = regexp.MustCompile(
	`^(\d{4}|20\d{6}|\d{2}-\d{2}|\d{2}-20\d{2}|20\d{2}-\d{2}-\d{2}|(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*-(\d{2}|20\d{2}))$`)

// stripDate drops one trailing date token of up to three segments, longest
// first so 2024-08-06 is one token rather than 08-06 after 2024. At least
// one segment is kept.
func stripDate(segs []string) ([]string, bool) {
	for take := 3; take >= 1; take-- {
		if len(segs) <= take {
			continue
		}

		if dateToken.MatchString(strings.Join(segs[len(segs)-take:], "-")) {
			return segs[:len(segs)-take], true
		}
	}

	return segs, false
}
