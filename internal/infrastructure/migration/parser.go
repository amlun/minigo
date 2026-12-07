package migration

import (
	"errors"
	"fmt"
	"strings"
)

type sections struct {
	up   string
	down string
}

type sqlToken struct {
	value      string
	start, end int
	directive  bool
}

func parseMigration(content string) (sections, error) {
	content = strings.TrimPrefix(content, "\ufeff")
	tokens, err := scanSQL(content)
	if err != nil {
		return sections{}, err
	}
	upStart, upEnd, downStart := 0, len(content), -1
	seenUp, seenDown, prefixSQL := false, false, false
	for _, token := range tokens {
		if !token.directive {
			if !seenUp && token.value != ";" {
				prefixSQL = true
			}
			continue
		}
		switch token.value {
		case "Up":
			if seenUp || seenDown || prefixSQL {
				return sections{}, errors.New("Up must appear once, before Down and before any SQL")
			}
			seenUp, upStart = true, token.end
		case "Down":
			if !seenUp || seenDown {
				return sections{}, errors.New("Down must appear once after Up")
			}
			seenDown, upEnd, downStart = true, token.start, token.end
		}
	}
	parsed := sections{up: content[upStart:upEnd]}
	if downStart >= 0 {
		parsed.down = content[downStart:]
	}
	if err := validateSection(parsed.up); err != nil {
		return sections{}, fmt.Errorf("Up section: %w", err)
	}
	if downStart >= 0 {
		if err := validateSection(parsed.down); err != nil {
			return sections{}, fmt.Errorf("Down section: %w", err)
		}
	}
	return parsed, nil
}

// validateSection rejects transaction control: COMMIT in a file would escape
// the transaction that must also write its schema_migrations record.
func validateSection(content string) error {
	tokens, err := scanSQL(content)
	if err != nil {
		return err
	}
	first, previous, executable := true, "", false
	for _, token := range tokens {
		if token.value == ";" {
			first, previous = true, ""
			continue
		}
		executable = true
		word := strings.ToUpper(token.value)
		if first {
			switch word {
			case "BEGIN", "START", "COMMIT", "END", "ROLLBACK", "ABORT", "SAVEPOINT", "RELEASE":
				return fmt.Errorf("transaction control %s is not allowed; each migration already runs in a transaction", word)
			case "\\":
				return errors.New("psql commands are not supported; use PostgreSQL SQL")
			}
			first, previous = false, word
			continue
		}
		if previous == "PREPARE" && word == "TRANSACTION" {
			return errors.New("PREPARE TRANSACTION is not allowed in a migration")
		}
		previous = ""
	}
	if !executable {
		return errors.New("empty SQL section")
	}
	return nil
}

// scanSQL recognizes comments and quoted text, but leaves SQL syntax checking
// to PostgreSQL. This keeps markers and semicolons inside functions/strings
// intact and supports lines larger than bufio.Scanner's default limit.
func scanSQL(content string) ([]sqlToken, error) {
	var tokens []sqlToken
	for i := 0; i < len(content); {
		start := i
		c := content[i]
		if strings.ContainsRune(" \t\r\n\f\v", rune(c)) {
			i++
			continue
		}
		if strings.HasPrefix(content[i:], "--") {
			end := strings.IndexByte(content[i:], '\n')
			if end < 0 {
				end = len(content)
			} else {
				end += i
			}
			lineStart := strings.LastIndexByte(content[:i], '\n') + 1
			fields := strings.Fields(content[i:end])
			if strings.TrimSpace(content[lineStart:i]) == "" && len(fields) >= 2 && fields[0] == "--" && fields[1] == "+migrate" {
				if len(fields) != 3 || (fields[2] != "Up" && fields[2] != "Down") {
					return nil, errors.New("migration markers must be exactly -- +migrate Up or -- +migrate Down")
				}
				tokens = append(tokens, sqlToken{value: fields[2], start: i, end: end, directive: true})
			}
			i = end
			continue
		}
		if strings.HasPrefix(content[i:], "/*") {
			depth := 1
			i += 2
			for i < len(content) && depth > 0 {
				switch {
				case strings.HasPrefix(content[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(content[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth != 0 {
				return nil, errors.New("unterminated SQL block comment")
			}
			continue
		}
		if c == '\'' || c == '"' {
			escape := c == '\'' && i > 0 && (content[i-1] == 'e' || content[i-1] == 'E') && (i < 2 || !wordByte(content[i-2]))
			i++
			closed := false
			for i < len(content) {
				if escape && content[i] == '\\' {
					i += 2
					continue
				}
				if content[i] == c {
					i++
					if i < len(content) && content[i] == c {
						i++
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("unterminated SQL quoted string or identifier")
			}
			tokens = append(tokens, sqlToken{start: start, end: i})
			continue
		}
		if c == '$' {
			if delimiter := dollarDelimiter(content[i:]); delimiter != "" {
				end := strings.Index(content[i+len(delimiter):], delimiter)
				if end < 0 {
					return nil, errors.New("unterminated SQL dollar-quoted string")
				}
				i += 2*len(delimiter) + end
				tokens = append(tokens, sqlToken{start: start, end: i})
				continue
			}
		}
		if wordByte(c) {
			i++
			for i < len(content) && (wordByte(content[i]) || content[i] == '$') {
				i++
			}
		} else {
			i++
		}
		tokens = append(tokens, sqlToken{value: content[start:i], start: start, end: i})
	}
	return tokens, nil
}

func wordByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 128
}

func dollarDelimiter(content string) string {
	for i := 1; i < len(content); i++ {
		if content[i] == '$' {
			return content[:i+1]
		}
		if !wordByte(content[i]) || (i == 1 && content[i] >= '0' && content[i] <= '9') {
			break
		}
	}
	return ""
}
