package checker

import (
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"uptimer/internal/model"
)

type codeRange struct{ from, to int }

// ParseCodes parses accepted status codes like "200-299, 301, 4xx".
func ParseCodes(spec string) ([]codeRange, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return []codeRange{{200, 299}}, nil
	}
	var out []codeRange
	for _, part := range strings.Split(spec, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		if len(part) == 3 && strings.HasSuffix(part, "xx") && part[0] >= '1' && part[0] <= '5' {
			base := int(part[0]-'0') * 100
			out = append(out, codeRange{base, base + 99})
			continue
		}
		if a, b, ok := strings.Cut(part, "-"); ok {
			from, err1 := strconv.Atoi(strings.TrimSpace(a))
			to, err2 := strconv.Atoi(strings.TrimSpace(b))
			if err1 != nil || err2 != nil || from > to || from < 100 || to > 599 {
				return nil, fmt.Errorf("invalid code range %q", part)
			}
			out = append(out, codeRange{from, to})
			continue
		}
		c, err := strconv.Atoi(part)
		if err != nil || c < 100 || c > 599 {
			return nil, fmt.Errorf("invalid status code %q", part)
		}
		out = append(out, codeRange{c, c})
	}
	if len(out) == 0 {
		return []codeRange{{200, 299}}, nil
	}
	return out, nil
}

func codeAccepted(code int, ranges []codeRange) bool {
	for _, r := range ranges {
		if code >= r.from && code <= r.to {
			return true
		}
	}
	return false
}

// ValidHeaderOps lists supported header assertion operators.
var ValidHeaderOps = []string{"exists", "absent", "equals", "contains", "regex"}

// CheckHeaders validates response headers against expectations; returns "" on success.
func CheckHeaders(h http.Header, expects []model.HeaderExpect) string {
	for _, e := range expects {
		vals, present := h[http.CanonicalHeaderKey(e.Name)]
		val := strings.Join(vals, ", ")
		switch e.Op {
		case "exists":
			if !present {
				return fmt.Sprintf("header %s is missing", e.Name)
			}
		case "absent":
			if present {
				return fmt.Sprintf("header %s is present", e.Name)
			}
		case "equals", "":
			if !present || val != e.Value {
				return fmt.Sprintf("header %s = %q, expected %q", e.Name, val, e.Value)
			}
		case "contains":
			if !present || !strings.Contains(strings.ToLower(val), strings.ToLower(e.Value)) {
				return fmt.Sprintf("header %s = %q does not contain %q", e.Name, val, e.Value)
			}
		case "regex":
			re, err := regexp.Compile(e.Value)
			if err != nil {
				return fmt.Sprintf("header %s: invalid regex: %v", e.Name, err)
			}
			if !present || !re.MatchString(val) {
				return fmt.Sprintf("header %s = %q does not match /%s/", e.Name, val, e.Value)
			}
		default:
			return fmt.Sprintf("header %s: unknown operator %q", e.Name, e.Op)
		}
	}
	return ""
}

// CheckKeyword checks body for keyword presence; returns "" on success.
func CheckKeyword(body []byte, keyword string, isRegex, invert bool) string {
	if keyword == "" {
		return ""
	}
	var found bool
	if isRegex {
		re, err := regexp.Compile(keyword)
		if err != nil {
			return "invalid keyword regex: " + err.Error()
		}
		found = re.Match(body)
	} else {
		found = strings.Contains(string(body), keyword)
	}
	if found != invert {
		return ""
	}
	snippet := strings.Join(strings.Fields(string(body)), " ")
	if len(snippet) > 80 {
		snippet = snippet[:80] + "…"
	}
	if invert {
		return fmt.Sprintf("keyword %q found [%s]", keyword, snippet)
	}
	return fmt.Sprintf("keyword %q not found [%s]", keyword, snippet)
}

// ParseExpectHeaders parses lines like "Content-Type contains json" or "X-Cache exists".
func ParseExpectHeaders(text string) ([]model.HeaderExpect, error) {
	var out []model.HeaderExpect
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, " ", 3)
		e := model.HeaderExpect{Name: strings.TrimSuffix(fields[0], ":")}
		if len(fields) == 1 {
			e.Op = "exists"
		} else {
			e.Op = strings.ToLower(fields[1])
			if len(fields) == 3 {
				e.Value = strings.TrimSpace(fields[2])
			}
		}
		valid := false
		for _, op := range ValidHeaderOps {
			if op == e.Op {
				valid = true
			}
		}
		if !valid {
			return nil, fmt.Errorf("line %d: unknown operator %q (use %s)", i+1, e.Op, strings.Join(ValidHeaderOps, ", "))
		}
		if e.Op == "regex" {
			if _, err := regexp.Compile(e.Value); err != nil {
				return nil, fmt.Errorf("line %d: %v", i+1, err)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// FormatExpectHeaders is the inverse of ParseExpectHeaders.
func FormatExpectHeaders(list []model.HeaderExpect) string {
	var sb strings.Builder
	for _, e := range list {
		sb.WriteString(e.Name + " " + e.Op)
		if e.Value != "" {
			sb.WriteString(" " + e.Value)
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

// ParseHeaderLines parses "Key: Value" lines into a map.
func ParseHeaderLines(text string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("line %d: expected \"Header: value\"", i+1)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// FormatHeaderLines is the inverse of ParseHeaderLines.
func FormatHeaderLines(h map[string]string) string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(k + ": " + h[k] + "\n")
	}
	return sb.String()
}
