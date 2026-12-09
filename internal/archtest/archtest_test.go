package archtest

import (
	"path/filepath"
	"testing"
)

func TestRepositoryArchitecture(t *testing.T) {
	if err := checkRepository(filepath.Join("..", ".."), func(failure string) { t.Error(failure) }); err != nil {
		t.Fatal(err)
	}
}
