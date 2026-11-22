package bootstrap

import (
	"testing"

	"github.com/gonzalop/hago/internal/auth"
)

func TestMain(m *testing.M) {
	auth.FastHashingForTests()
	m.Run()
}
