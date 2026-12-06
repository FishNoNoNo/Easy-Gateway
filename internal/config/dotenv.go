package config

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// bom is the UTF-8 byte order mark some Windows editors prepend. It is built
// from bytes so this source file never contains the character itself.
var bom = string([]byte{0xEF, 0xBB, 0xBF})

// LoadDotenv reads KEY=VALUE pairs from a .env file into the process
// environment. It follows the subset of the format that common loaders accept:
//
//	# comment
//	export KEY=value
//	KEY="quoted value"
//	KEY='single quoted'
//	KEY=value # trailing comment
//	EMPTY=
//
// Existing environment variables always win: a .env file never overrides what
// the operator explicitly exported. A missing file is not an error.
func LoadDotenv(path string) (loaded bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), bom))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			return true, fmt.Errorf("%s:%d: expected KEY=VALUE", path, lineNo)
		}
		key := strings.TrimSpace(line[:eq])
		if key == "" {
			return true, fmt.Errorf("%s:%d: empty key", path, lineNo)
		}
		val, err := parseDotenvValue(strings.TrimSpace(line[eq+1:]))
		if err != nil {
			return true, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, val); err != nil {
			return true, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
	}
	return true, sc.Err()
}

// parseDotenvValue handles quoting and trailing comments.
func parseDotenvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '"':
		return parseDoubleQuoted(raw)
	case '\'':
		return parseSingleQuoted(raw)
	}
	// Unquoted: a '#' preceded by whitespace starts a comment.
	for i := 1; i < len(raw); i++ {
		if raw[i] == '#' && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			raw = raw[:i]
			break
		}
	}
	return strings.TrimSpace(raw), nil
}

func parseSingleQuoted(raw string) (string, error) {
	end := strings.IndexByte(raw[1:], '\'')
	if end < 0 {
		return "", fmt.Errorf("unterminated single quote")
	}
	return raw[1 : 1+end], nil
}

func parseDoubleQuoted(raw string) (string, error) {
	var b strings.Builder
	i := 1
	for i < len(raw) {
		c := raw[i]
		if c == '"' {
			rest := strings.TrimSpace(raw[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return "", fmt.Errorf("unexpected trailing content after closing quote")
			}
			return b.String(), nil
		}
		if c == '\\' && i+1 < len(raw) {
			i++
			switch raw[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"', '\\':
				b.WriteByte(raw[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(raw[i])
			}
			i++
			continue
		}
		b.WriteByte(c)
		i++
	}
	return "", fmt.Errorf("unterminated double quote")
}
