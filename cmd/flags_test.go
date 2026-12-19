package cmd

import "testing"

func TestValidateGranularity(t *testing.T) {
	t.Setenv("FUZZ_MODE", "")
	for _, value := range []string{"", "goroutine", " Goroutine "} {
		if err := ValidateGranularity(value); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"function", " Func ", "invalid"} {
		if ValidateGranularity(value) == nil {
			t.Errorf("accepted %q", value)
		}
	}
	t.Setenv("FUZZ_MODE", "function")
	if ValidateGranularity("") == nil || ValidateGranularity("goroutine") != nil {
		t.Fatal("CLI must override FUZZ_MODE")
	}
}
