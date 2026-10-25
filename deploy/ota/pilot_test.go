package ota_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Процедура выката на партии (deploy/ota/pilot.sh, R1.8.5) проверяется с
// подставной командой alveola: она записывает аргументы и стандартный
// ввод каждого вызова и отвечает по таблице — сводка выката берётся по
// очереди из файлов status.N.

// stub — подставная alveola в каталоге dir.
const stub = `#!/usr/bin/env bash
set -eu
dir="$(dirname "$0")"
n=$(ls "$dir"/call.* 2>/dev/null | wc -l | tr -d ' ')
printf '%s\n' "$*" > "$dir/call.$n"
cat > "$dir/stdin.$n"
case "$*" in
"firmware rollout status")
    i=$(cat "$dir/status.i" 2>/dev/null || echo 0)
    f="$dir/status.$i"
    [ -f "$f" ] || exit 1
    echo $((i + 1)) > "$dir/status.i"
    cat "$f"
    ;;
"firmware keys"*) echo "ключи подписи совпадают с выжженными в партии" ;;
*) echo "ok" ;;
esac
`

type env struct {
	dir, release, batch string
}

func newEnv(t *testing.T, batch string) env {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "alveola"), []byte(stub), 0o700)) // #nosec G306 -- исполняемая заглушка теста
	release := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(release, "digests.txt"), []byte("aa\nbb\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(release, "app-signed.bin"), []byte("IMAGE"), 0o600))
	path := filepath.Join(t.TempDir(), "batch.csv")
	require.NoError(t, os.WriteFile(path, []byte(batch), 0o600))
	return env{dir: dir, release: release, batch: path}
}

// status — очередная сводка выката, которую отдаст заглушка.
func (e env) status(t *testing.T, i int, state string, succeeded int) {
	t.Helper()
	body := "rollout_id: r\nversion: 0.4.0\nstate: " + state + "\npause_reason: -\nfailures: 0/1\n"
	if state == "PAUSED" {
		body = strings.Replace(body, "pause_reason: -", "pause_reason: FAILURE_THRESHOLD", 1)
	}
	if succeeded > 0 {
		body += "devices.SUCCEEDED: " + itoa(succeeded) + "\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(e.dir, "status."+itoa(i)), []byte(body), 0o600))
}

func itoa(n int) string { return strconv.Itoa(n) }

func (e env) run(t *testing.T, extra []string, args ...string) (int, string) {
	t.Helper()
	// #nosec G204 -- аргументы — константы теста
	cmd := exec.CommandContext(t.Context(), "bash", append([]string{"pilot.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "ALVEOLA="+filepath.Join(e.dir, "alveola"), "RELEASE_DIR="+e.release,
		"BATCH="+e.batch, "WATCH_INTERVAL=0")
	cmd.Env = append(cmd.Env, extra...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), out.String()
	}
	require.NoError(t, err)
	return 0, out.String()
}

// calls — аргументы и ввод вызовов заглушки по порядку.
func (e env) calls(t *testing.T) (args, stdin []string) {
	t.Helper()
	for i := 0; ; i++ {
		a, err := os.ReadFile(filepath.Join(e.dir, "call."+itoa(i)))
		if errors.Is(err, os.ErrNotExist) {
			return args, stdin
		}
		require.NoError(t, err)
		in, err := os.ReadFile(filepath.Join(e.dir, "stdin."+itoa(i)))
		require.NoError(t, err)
		args, stdin = append(args, strings.TrimSpace(string(a))), append(stdin, string(in))
	}
}

const batch = "serial_number,stage\nALV-1,sample\nALV-2,ota\nALV-3,ota\nALV-4,\nALV-5,rest\n"

// Подготовка: ключи — через стандартный ввод файлом digests.txt выпуска;
// активного выката нет; перечень выпусков.
func TestPilot_Preflight(t *testing.T) {
	t.Parallel()
	e := newEnv(t, batch)
	code, out := e.run(t, nil, "preflight")
	require.Equal(t, 0, code, out)
	args, stdin := e.calls(t)
	assert.Equal(t, []string{"firmware keys --digests /dev/stdin", "firmware rollout status", "firmware releases"}, args)
	assert.Equal(t, "aa\nbb\n", stdin[0])
	assert.Contains(t, out, "группа ota: 2")
	assert.Contains(t, out, "группа rest: 2")

	active := newEnv(t, batch)
	active.status(t, 0, "RUNNING", 0)
	code, out = active.run(t, nil, "preflight")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "есть активный выкат")

	two := newEnv(t, "serial_number,stage\nALV-1,sample\nALV-2,sample\nALV-3,ota\n")
	code, out = two.run(t, nil, "preflight")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "устройство-образец — одно")

	bad := newEnv(t, "serial_number,stage\nALV-1,first\n")
	code, _ = bad.run(t, nil, "preflight")
	assert.NotEqual(t, 0, code, "неизвестная группа")
}

// Группы: образец — начало выката с ключами партии и подтверждением
// secure_version; группа OTA и остальные — пополнение после обновления
// прежних групп, остальные — только с порогом доли отказов: порог 1 снят,
// иначе он остановил бы выкат на первом отказе. Устройства — через
// стандартный ввод.
func TestPilot_Stages(t *testing.T) {
	t.Parallel()
	e := newEnv(t, batch)
	e.status(t, 0, "RUNNING", 1)
	e.status(t, 1, "RUNNING", 3)
	code, out := e.run(t, []string{"VERSION=0.4.0", "CONFIRM_SECURE_VERSION=2"}, "stage", "sample")
	require.Equal(t, 0, code, out)
	code, out = e.run(t, nil, "stage", "ota")
	require.Equal(t, 0, code, out)
	code, out = e.run(t, []string{"MAX_FAILURE_PERCENT=30"}, "stage", "rest")
	require.Equal(t, 0, code, out)
	code, out = e.run(t, nil, "publish")
	require.Equal(t, 0, code, out)
	args, stdin := e.calls(t)
	assert.Equal(t, []string{
		"firmware rollout start --version 0.4.0 --batch /dev/stdin --key-digests aa,bb, --confirm-secure-version 2",
		"firmware rollout status",
		"firmware rollout set --add-batch /dev/stdin",
		"firmware rollout status",
		"firmware rollout set --add-batch /dev/stdin --no-failure-limit --max-failure-percent 30",
		"firmware publish --file /dev/stdin",
	}, args)
	assert.Equal(t, []string{"serial_number\nALV-1\n", "", "serial_number\nALV-2\nALV-3\n", "",
		"serial_number\nALV-4\nALV-5\n", "IMAGE"}, stdin)

	code, _ = e.run(t, nil, "stage", "sample")
	assert.NotEqual(t, 0, code, "без VERSION")
}

// Следующая группа не добавляется, пока прежние не обновились или выкат
// остановлен.
func TestPilot_StageGate(t *testing.T) {
	t.Parallel()
	early := newEnv(t, batch)
	early.status(t, 0, "RUNNING", 0)
	code, out := early.run(t, nil, "stage", "ota")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "группа sample ещё не обновлена (успешно 0 из 1)")

	partial := newEnv(t, batch)
	partial.status(t, 0, "RUNNING", 2)
	code, out = partial.run(t, nil, "stage", "rest")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "группа ota ещё не обновлена (успешно 2 из 3)")

	paused := newEnv(t, batch)
	paused.status(t, 0, "PAUSED", 1)
	code, out = paused.run(t, nil, "stage", "ota")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "выкат в состоянии PAUSED")

	for _, e := range []env{early, partial, paused} {
		args, _ := e.calls(t)
		assert.Equal(t, []string{"firmware rollout status"}, args, "группа не добавлена")
	}
}

// Наблюдение за группой: до исхода каждого устройства группы и прежних
// групп (0), автопауза (3), срок истёк (4).
func TestPilot_Watch(t *testing.T) {
	t.Parallel()
	ok := newEnv(t, batch)
	ok.status(t, 0, "RUNNING", 1)
	ok.status(t, 1, "RUNNING", 2)
	ok.status(t, 2, "RUNNING", 3)
	code, out := ok.run(t, nil, "watch", "ota")
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "группа ota обновлена")

	paused := newEnv(t, batch)
	paused.status(t, 0, "RUNNING", 1)
	paused.status(t, 1, "PAUSED", 1)
	code, out = paused.run(t, nil, "watch", "ota")
	assert.Equal(t, 3, code, out)
	assert.Contains(t, out, "FAILURE_THRESHOLD")

	slow := newEnv(t, batch)
	slow.status(t, 0, "RUNNING", 0)
	code, out = slow.run(t, []string{"WATCH_TIMEOUT=0"}, "watch", "sample")
	assert.Equal(t, 4, code, out)
}
