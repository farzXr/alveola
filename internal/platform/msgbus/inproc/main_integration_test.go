//go:build integration

package inproc

import (
	"os"
	"testing"

	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }
