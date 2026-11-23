package inference

import "testing"

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		list  string
		want  Disabled
		names string
	}{
		{"", 0, ""},
		{" f-callee, g-child ,g-child", Disabled(GChild | FCallee), "g-child,f-callee"},
		{"g-parent,g-child,g-sibling,g-sibling-all,f-caller,f-callee",
			Disabled(GParent | GChild | GSibling | GSiblingAll | FCaller | FCallee),
			"g-parent,g-child,g-sibling,g-sibling-all,f-caller,f-callee"},
	} {
		got, err := Parse(tc.list)
		if err != nil || got != tc.want || got.String() != tc.names {
			t.Errorf("Parse(%q) = %q, %v; want %q", tc.list, got, err, tc.names)
		}
	}

	for _, list := range []string{"unknown", ",g-parent", "g-child,", "g-child,,f-caller", " "} {
		if _, err := Parse(list); err == nil {
			t.Errorf("Parse(%q) accepted an invalid list", list)
		}
	}
}
