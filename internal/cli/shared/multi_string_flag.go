package shared

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// MultiStringFlag collects repeatable string flag values while rejecting empty
// entries so callers can bind it directly with flag.FlagSet.Var.
type MultiStringFlag []string

func (m *MultiStringFlag) String() string {
	if m == nil {
		return ""
	}
	return strings.Join(*m, ",")
}

func (m *MultiStringFlag) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("value cannot be empty")
	}
	*m = append(*m, trimmed)
	return nil
}

// RepeatablePathFlag preserves the operator's exact file names, including
// whitespace. Distinct file names must not be collapsed into one another.
type RepeatablePathFlag []string

func (p *RepeatablePathFlag) String() string {
	return (*MultiStringFlag)(p).String()
}

func (p *RepeatablePathFlag) Set(value string) error {
	if value == "" {
		return fmt.Errorf("path cannot be empty")
	}
	if runtime.GOOS == "windows" {
		for _, part := range strings.Split(filepath.ToSlash(value), "/") {
			if part != "." && part != ".." && strings.TrimRight(part, " .") != part {
				return fmt.Errorf("Windows cannot select this path unambiguously: %q", value)
			}
		}
	}
	*p = append(*p, value)
	return nil
}
