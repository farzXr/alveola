//go:build integration

package schemareg_test

import (
	"os"
	"testing"

	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }
