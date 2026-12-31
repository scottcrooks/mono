package core

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCommandFromPartsAllowsUVArgumentVector(t *testing.T) {
	cmd, err := CommandFromParts(context.Background(), []string{"uv", "sync", "--project", ".", "--locked", "--all-packages"})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(cmd.Path) != "uv" || len(cmd.Args) < 2 || !reflect.DeepEqual(cmd.Args[1:], []string{"sync", "--project", ".", "--locked", "--all-packages"}) {
		t.Fatalf("uv command vector mismatch: path=%q args=%q", cmd.Path, cmd.Args)
	}
}
