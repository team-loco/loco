package paginate

import (
	"errors"
	"slices"
	"testing"
)

func TestAllCollectsEveryPage(t *testing.T) {
	pages := map[string]struct {
		items []string
		next  string
	}{
		"":   {[]string{"a", "b"}, "p2"},
		"p2": {[]string{"c"}, ""},
	}
	got, err := All(func(token string) ([]string, string, error) {
		page := pages[token]
		return page.items, page.next, nil
	})
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
}

func TestAllRejectsRepeatedToken(t *testing.T) {
	_, err := All(func(string) ([]string, string, error) {
		return []string{"a"}, "same", nil
	})
	if !errors.Is(err, ErrRepeatedPageToken) {
		t.Fatalf("error = %v, want ErrRepeatedPageToken", err)
	}
}

func TestAllReturnsFetchError(t *testing.T) {
	fetchErr := errors.New("boom")
	_, err := All(func(string) ([]string, string, error) {
		return nil, "", fetchErr
	})
	if !errors.Is(err, fetchErr) {
		t.Fatalf("error = %v, want %v", err, fetchErr)
	}
}

func TestFirstStopsAtLimit(t *testing.T) {
	var fetched []string
	got, err := First(3, func(token string) ([]string, string, error) {
		fetched = append(fetched, token)
		if token == "" {
			return []string{"a", "b"}, "p2", nil
		}
		return []string{"c", "d"}, "p3", nil
	})
	if err != nil {
		t.Fatalf("First: %v", err)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	if want := []string{"", "p2"}; !slices.Equal(fetched, want) {
		t.Fatalf("fetched pages %v, want %v", fetched, want)
	}
}
