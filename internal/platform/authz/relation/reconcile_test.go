package relation

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Расхождения — по ячейкам: лишний кортеж (движок шире), недостающий
// (уже), разные роли одной ячейки; совпадающие и ячейки с
// неопубликованными записями — не расхождения.
func TestCompare(t *testing.T) {
	t.Parallel()
	admin := Tuple{Entity{"organization", "T"}, "admin", Subject{"user", "U"}}
	viewer := Tuple{Entity{"organization", "T"}, "viewer", Subject{"user", "U"}}
	owner := Tuple{Entity{"organization", "T"}, "owner", Subject{"user", "O"}}
	dev := Tuple{Entity{"device", "D"}, "organization", Subject{"organization", "T"}}
	desired := State{"role:U": {viewer}, "role:O": {owner}, "dev": {dev}, "pending": {admin}}
	actual := State{"role:U": {admin}, "role:O": {owner}, "extra": {admin}}

	drifts := Compare(desired, actual, map[string]bool{"pending": true})
	keys := make([]string, 0, len(drifts))
	for _, d := range drifts {
		keys = append(keys, d.Key)
	}
	assert.Equal(t, []string{"dev", "extra", "role:U"}, keys, "по ключу; совпадающая ячейка и ячейка в пути пропущены")
	assert.False(t, drifts[0].Wider(), "недостающее отношение — права движка уже")
	assert.True(t, drifts[1].Wider(), "лишнее отношение — шире")
	assert.True(t, drifts[2].Wider(), "другая роль в ячейке — тоже шире (admin вместо viewer)")
}
