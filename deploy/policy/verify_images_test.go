package policy_test

import (
	"bytes"
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Подпись и перечень состава требуются от образов реестра платформы в
// основных и в init-контейнерах (R1.8.1, T-62): проверка, охватившая только
// основные, пропустила бы образ без неё через init-контейнер. Поведение на
// кластере проверяет scripts/test-admission.sh, а здесь — что ни одна
// проверка основных контейнеров не осталась без пары для init-контейнеров.
func TestVerifyImages_InitContainersCovered(t *testing.T) {
	t.Parallel()
	policy, err := os.ReadFile("verify-images.yaml")
	require.NoError(t, err)
	checks := regexp.MustCompile(`images\.containers\.map\(image, (.+?)\)\.all`).FindAllSubmatch(policy, -1)
	require.Len(t, checks, 2, "подпись и перечень состава")
	for _, c := range checks {
		want := "images.initContainers.map(image, " + string(c[1]) + ").all"
		assert.True(t, bytes.Contains(policy, []byte(want)), "нет проверки: %s", want)
	}
}
