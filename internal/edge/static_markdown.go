package edge

import (
	"mime"
	"net/http"
	"os"
	"strings"
)

const staticMarkdownType = "text/markdown; charset=utf-8"

type staticRepresentation struct {
	path        string
	info        os.FileInfo
	contentType string
	varies      bool
}

func selectStaticRepresentation(fp string, fi os.FileInfo, accept http.Header) staticRepresentation {
	rep := staticRepresentation{path: fp, info: fi}
	if !fi.Mode().IsRegular() || !strings.HasSuffix(fp, ".html") {
		return rep
	}
	twin := strings.TrimSuffix(fp, ".html") + ".md"
	ti, err := os.Lstat(twin)
	if err != nil || !ti.Mode().IsRegular() {
		return rep
	}
	rep.varies = true
	if prefersMarkdown(accept) {
		rep.path, rep.info, rep.contentType = twin, ti, staticMarkdownType
	}
	return rep
}

// prefersMarkdown compares the quality of the two UTF-8 representations.
// Specificity wins before quality: an explicit refusal cannot be undone by
// a wildcard with a higher qvalue.
func prefersMarkdown(accept http.Header) bool {
	type quality struct{ specificity, params, q int }
	best := [2]quality{{specificity: -1}, {specificity: -1}}
	for _, field := range accept.Values("Accept") {
		for _, raw := range splitAccept(field, ',') {
			parts := splitAccept(raw, ';')
			q, boundary, valid := 1000, len(parts), true
			for i, param := range parts[1:] {
				name, value, _ := strings.Cut(param, "=")
				name = strings.ToLower(strings.TrimSpace(name))
				if name == "q" {
					if boundary != len(parts) {
						valid = false
						break
					}
					boundary = i + 1
					q, valid = staticAcceptQuality(strings.TrimSpace(value))
					if !valid {
						break
					}
				} else if i+1 > boundary {
					// Extensions have their own parameter namespace. A bare
					// token is also a valid Accept extension.
					if !isToken(strings.TrimSpace(param)) {
						if _, _, err := mime.ParseMediaType("text/plain;" + param); err != nil {
							valid = false
							break
						}
					}
				} else if name != "charset" {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			media, params, err := mime.ParseMediaType(strings.Join(parts[:boundary], ";"))
			if err != nil {
				continue
			}
			for name, value := range params {
				if name != "charset" || !strings.EqualFold(value, "utf-8") {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			for i, target := range []string{"text/markdown", "text/html"} {
				specificity := -1
				switch media {
				case "*/*":
					specificity = 0
				case "text/*":
					specificity = 1
				case target:
					specificity = 2
				}
				if specificity < 0 {
					continue
				}
				b := &best[i]
				count := len(params)
				if specificity > b.specificity || (specificity == b.specificity &&
					(count > b.params || (count == b.params && q > b.q))) {
					*b = quality{specificity, count, q}
				}
			}
		}
	}
	return best[0].q > 0 && best[0].q > best[1].q
}

// splitAccept leaves quoted delimiters and escaped quotes inside their value.
// ParseMediaType rejects malformed ranges after the split.
func splitAccept(value string, delimiter byte) []string {
	var parts []string
	start, quoted, escaped := 0, false, false
	for i := 0; i < len(value); i++ {
		switch {
		case escaped:
			escaped = false
		case quoted && value[i] == '\\':
			escaped = true
		case value[i] == '"':
			quoted = !quoted
		case !quoted && value[i] == delimiter:
			parts = append(parts, value[start:i])
			start = i + 1
		}
	}
	return append(parts, value[start:])
}

// staticAcceptQuality accepts only HTTP's qvalue grammar, in thousandths.
func staticAcceptQuality(value string) (int, bool) {
	if len(value) == 0 || (value[0] != '0' && value[0] != '1') {
		return 0, false
	}
	q := int(value[0]-'0') * 1000
	if len(value) == 1 {
		return q, true
	}
	if value[1] != '.' || len(value) > 5 {
		return 0, false
	}
	place := 100
	for i := 2; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' || (value[0] == '1' && value[i] != '0') {
			return 0, false
		}
		q += int(value[i]-'0') * place
		place /= 10
	}
	return q, true
}
