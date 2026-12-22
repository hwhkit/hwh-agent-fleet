package cli

import (
	"reflect"
	"testing"
)

func TestWithModel(t *testing.T) {
	args := []string{"--yes", "--model", "{model}", "--msg", "x", "--as={model}"}
	if got := withModel(args, "sonnet"); !reflect.DeepEqual(got, []string{"--yes", "--model", "sonnet", "--msg", "x", "--as=sonnet"}) {
		t.Fatal(got)
	}
	if got := withModel(args, ""); !reflect.DeepEqual(got, []string{"--yes", "--msg", "x"}) {
		t.Fatal(got) // no model: the flag and its value disappear
	}
}
