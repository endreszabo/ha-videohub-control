package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// SourceList is a list of input references: "5", "1-4", "@group" or "all".
// YAML accepts a sequence mixing numbers and strings, or a single scalar;
// the environment takes a comma separated list.
type SourceList []string

// UnmarshalYAML implements goccy/go-yaml's InterfaceUnmarshaler.
func (l *SourceList) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
		*l = nil
	case []any:
		out := make(SourceList, 0, len(v))
		for _, e := range v {
			s, err := scalar(e)
			if err != nil {
				return err
			}
			out = append(out, s)
		}
		*l = out
	default:
		s, err := scalar(v)
		if err != nil {
			return err
		}
		*l = SourceList{s}
	}
	return nil
}

func scalar(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v), nil
	case int, int64, uint64:
		return fmt.Sprint(v), nil
	}
	return "", fmt.Errorf("source %v: want a number, \"a-b\", \"@group\" or \"all\"", v)
}

// UnmarshalText splits a comma separated list (environment variables).
func (l *SourceList) UnmarshalText(b []byte) error {
	*l = nil
	for s := range strings.SplitSeq(string(b), ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

// resolve turns references into sorted, unique 1-based input numbers. all is
// true for "all", which must be the only entry. Groups must not refer to
// other groups.
func (l SourceList) resolve(groups map[string]SourceList, inGroup bool) (inputs []int, all bool, err error) {
	var errs []error
	for _, ref := range l {
		switch {
		case strings.EqualFold(ref, "all"):
			if inGroup || len(l) > 1 {
				errs = append(errs, errors.New(`"all" must be the only source`))
				continue
			}
			return nil, true, nil
		case strings.HasPrefix(ref, "@"):
			if inGroup {
				errs = append(errs, fmt.Errorf("%q: groups cannot refer to other groups", ref))
				continue
			}
			g, ok := groups[ref[1:]]
			if !ok {
				errs = append(errs, fmt.Errorf("%q: unknown source group", ref))
				continue
			}
			in, _, err := g.resolve(nil, true)
			if err != nil {
				errs = append(errs, fmt.Errorf("source group %q: %w", ref[1:], err))
				continue
			}
			inputs = append(inputs, in...)
		default:
			lo, hi, isRange := strings.Cut(ref, "-")
			a, errA := strconv.Atoi(strings.TrimSpace(lo))
			b, errB := a, error(nil)
			if isRange {
				b, errB = strconv.Atoi(strings.TrimSpace(hi))
			}
			if errA != nil || errB != nil || a < 1 || b < a {
				errs = append(errs, fmt.Errorf("%q: want a number >= 1, a range \"a-b\", \"@group\" or \"all\"", ref))
				continue
			}
			for i := a; i <= b; i++ {
				inputs = append(inputs, i)
			}
		}
	}
	if len(errs) > 0 {
		return nil, false, errors.Join(errs...)
	}
	slices.Sort(inputs)
	return slices.Compact(inputs), false, nil
}
