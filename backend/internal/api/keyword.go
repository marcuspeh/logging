package api

import (
	"fmt"
	"strings"
	"unicode"
)

// keywordMatcher tests a log message against a parsed keyword expression.
//
// The expression language is flat — one layer, no nesting:
//
//	term := word | "quoted phrase"
//	expr := term ((AND | OR) term)*
//
// Adjacent terms are implicitly AND-ed, so "payment timeout" requires
// both. OR separates alternatives and binds looser than AND (SQL
// precedence), so "a OR b AND c" means "a OR (b AND c)". Quoted text is
// taken literally, which is how a term that is itself "and" or "or" is
// expressed. Matching is case-insensitive.
type keywordMatcher struct {
	// groups is a disjunction of conjunctions: a message matches when
	// any group has all of its terms present.
	groups [][]string
}

// keywordToken is either a search term or a boolean operator.
type keywordToken struct {
	text string // lowercased term text
	op   string // "AND", "OR", or "" for a term
}

// parseKeyword compiles a raw keyword expression into a matcher.
func parseKeyword(raw string) (*keywordMatcher, error) {
	toks, err := tokenizeKeyword(raw)
	if err != nil {
		return nil, err
	}

	var groups [][]string
	var cur []string
	for _, tk := range toks {
		if tk.op != "" {
			// OR closes the current group. AND is implicit between
			// adjacent terms, so it only needs to not break the group.
			if tk.op == "OR" && len(cur) > 0 {
				groups = append(groups, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, tk.text)
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("must contain at least one search term")
	}
	return &keywordMatcher{groups: groups}, nil
}

// compileKeyword parses raw into a matcher. An empty expression yields a
// nil matcher, which matches every message.
func compileKeyword(raw string) (*keywordMatcher, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	return parseKeyword(raw)
}

// tokenizeKeyword splits a raw expression into terms and operators.
// A double-quoted run is one literal term; the reserved words "and" and
// "or" are operators unless quoted.
func tokenizeKeyword(raw string) ([]keywordToken, error) {
	var toks []keywordToken
	rs := []rune(raw)
	for i := 0; i < len(rs); {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		if rs[i] == '"' {
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				j++
			}
			if j == len(rs) {
				return nil, fmt.Errorf("unterminated quoted phrase")
			}
			text := strings.ToLower(string(rs[i+1 : j]))
			i = j + 1
			// An empty phrase contributes no term.
			if text != "" {
				toks = append(toks, keywordToken{text: text})
			}
			continue
		}
		j := i
		for j < len(rs) && !unicode.IsSpace(rs[j]) && rs[j] != '"' {
			j++
		}
		text := strings.ToLower(string(rs[i:j]))
		i = j
		switch text {
		case "and":
			toks = append(toks, keywordToken{op: "AND"})
		case "or":
			toks = append(toks, keywordToken{op: "OR"})
		default:
			toks = append(toks, keywordToken{text: text})
		}
	}
	return toks, nil
}

// match reports whether the message satisfies the expression.
func (m *keywordMatcher) match(message string) bool {
	if m == nil || len(m.groups) == 0 {
		return true
	}
	// ToLower returns its input unchanged when there is nothing to
	// fold, so the common case allocates nothing.
	lower := strings.ToLower(message)
	for _, group := range m.groups {
		if containsAll(lower, group) {
			return true
		}
	}
	return false
}

// containsAll reports whether lower contains every term.
func containsAll(lower string, terms []string) bool {
	for _, t := range terms {
		if !strings.Contains(lower, t) {
			return false
		}
	}
	return true
}
