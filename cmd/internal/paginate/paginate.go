// Package paginate reads every page of a list RPC.
package paginate

import (
	"errors"
	"fmt"
)

var ErrRepeatedPageToken = errors.New("listing returned a repeated page token")

// All calls fetch with each page token until it returns an empty next
// token, so a client never reads only the first page of a list RPC.
func All[T any](fetch func(token string) ([]T, string, error)) ([]T, error) {
	return collect(0, fetch)
}

// First is All that stops once it holds limit items and returns at most limit.
func First[T any](limit int, fetch func(token string) ([]T, string, error)) ([]T, error) {
	return collect(limit, fetch)
}

// collect reads pages until the listing ends or holds limit items; a limit of 0 reads them all.
func collect[T any](limit int, fetch func(token string) ([]T, string, error)) ([]T, error) {
	var all []T
	var token string
	seen := make(map[string]struct{})
	for {
		items, next, err := fetch(token)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if limit > 0 && len(all) >= limit {
			return all[:limit], nil
		}
		if next == "" {
			return all, nil
		}
		if _, duplicate := seen[next]; duplicate {
			return nil, fmt.Errorf("%w: %q", ErrRepeatedPageToken, next)
		}
		seen[next] = struct{}{}
		token = next
	}
}
