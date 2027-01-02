package builder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/store"
)

const (
	maxDesignFile = 4 << 20 // site.yaml: what its loader takes
	// maxClaimText is how long a flag's sentence gets. An agent's answer cuts one at 500 characters, and it must say there
	// what the card says.
	maxClaimText = 460
	maxClaims    = 20 // of each kind, before a sentence is made
)

// claimFlags are the flags for what the change only claims in site.yaml. Reef finds them by comparing the file with what
// it was, and goes by nothing that the agent says of its change. Nothing tells Reef yet that a person said or confirmed
// a value, so each such claim is flagged.
func (b *Builder) claimFlags(ctx context.Context, base, commit string, changed []string) ([]store.Flag, error) {
	if !slices.Contains(changed, "site.yaml") {
		return nil, nil
	}
	unread := []store.Flag{{Kind: store.FlagClaimsUnread, Severity: store.Red, Paths: []string{"site.yaml"},
		Detail: "site.yaml can't be compared with what it was, so Reef can't say what the agent only claims in it: read the file itself"}}
	var side [2][]byte
	for i, c := range []string{base, commit} {
		data, err := b.WS.File(ctx, c, "site.yaml", maxDesignFile)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, ErrNotFile):
			return unread, nil
		case err != nil:
			return nil, err
		}
		side[i] = append([]byte{}, data...) // never nil: the file is there
	}
	return claimsOf(side[0], side[1], unread), nil
}

func claimsOf(was, is []byte, unread []store.Flag) (out []store.Flag) {
	defer func() {
		if recover() != nil { // on a file that the agent shaped
			out = unread
		}
	}()
	found, all, err := manifest.Claims(was, is, maxClaims)
	if err != nil {
		return unread
	}
	of := func(k manifest.Claim) (of []manifest.Claimed) {
		for _, c := range found {
			if c.Claim == k {
				of = append(of, c)
			}
		}
		return of
	}
	add := func(kind store.FlagKind, sev store.Severity, says string, list []string, all int) {
		if all > 0 {
			out = append(out, store.Flag{Kind: kind, Severity: sev, Detail: claimList(says, list, all), Paths: []string{"site.yaml"}})
		}
	}
	plain := func(k manifest.Claim) (l []string) {
		for _, c := range of(k) {
			s := shownPath(c.At)
			if c.What != "" {
				s += " (" + c.What + ")"
			}
			l = append(l, s)
		}
		return l
	}
	word := func(k manifest.Claim, sev store.Severity, before, after string) {
		said := of(k)
		who, one := "people", len(said) > 0 && said[0].By != "" && all[k] == len(said)
		for _, c := range said {
			one = one && c.By == said[0].By
		}
		if one {
			who = inQuotes(said[0].By)
		}
		var list []string
		for _, c := range said {
			s := shownPath(c.At)
			switch {
			case one:
			case c.By == "":
				s += " (nobody is named)"
			default:
				s += " (" + inQuotes(c.By) + ")"
			}
			list = append(list, s)
		}
		add(store.FlagAgentSays, sev, before+who+after, list, all[k])
	}
	word(manifest.ClaimSaidOther, store.Red, "a value changed, and the agent says that ", " said so. Reef has no message or click of theirs for it: ")
	word(manifest.ClaimSaid, store.Amber, "the agent says that ", " said this, and Reef has no message or click of theirs for it: ")
	add(store.FlagDoubtGone, store.Red, "the design doubts this no longer, and Reef has no person's confirmation of it: ", plain(manifest.ClaimSettled), all[manifest.ClaimSettled])
	add(store.FlagValueMoved, store.Red, "a value changed, and the design names no new source for it: ", plain(manifest.ClaimMoved), all[manifest.ClaimMoved])
	add(store.FlagTweakWider, store.Red, "a tweak is a person's now, moves another value or lets more through, and Reef has no message or click of a person's for it: ", plain(manifest.ClaimTweak), all[manifest.ClaimTweak])
	return out
}

// shownPath is a path in the design for a sentence. It is always in quotes: its words are the agent's.
func shownPath(s string) string { return inQuotesTo(s, 100) }

// claimList is the sentence with as much of the list as it has room for, and how many more there are.
func claimList(says string, list []string, all int) string {
	n := 0
	for i, s := range list {
		more := ""
		if all > i+1 {
			more = fmt.Sprintf(" and %d more", all-i-1)
		}
		if i > 0 {
			s = ", " + s
		}
		if len(says)+len(s)+len(more) > maxClaimText {
			break
		}
		says += s
		n++
	}
	if n < all {
		says = strings.TrimSuffix(says, " ") + fmt.Sprintf(" and %d more", all-n)
	}
	return says
}
