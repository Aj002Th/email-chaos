package graph

import (
	"testing"
)

func FuzzGraphFilter(f *testing.F) {
	f.Add("isRead eq false")
	f.Add("subject contains 'mail-chaos' and isRead eq false")
	f.Add("contains(subject,'x') or not (isDraft eq true)")
	f.Add("badfield eq 1")
	f.Add("((((")
	f.Fuzz(func(t *testing.T, s string) {
		n, err := parseFilter(s)
		if err != nil {
			return
		}
		_ = n.match(msgView{})
	})
}
