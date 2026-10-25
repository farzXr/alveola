# syntax=docker/dockerfile:1
#
# Образ платформы (13a-technology-stack.md, раздел 8): статический
# бинарь без CGO в distroless static, от непривилегированного
# пользователя. В образе нет ни оболочки, ни пакетного менеджера: при
# блокирующем шаге Trivy это означает отсутствие уязвимостей в
# неиспользуемых утилитах, а при удалённом выполнении кода — отсутствие
# интерпретатора команд.

# Сборка выполняется на платформе сборщика и кросс-компилируется под
# целевую (TARGETOS/TARGETARCH задаёт BuildKit): на Mac с Apple Silicon
# образ для linux/amd64 собирается без эмуляции.
# Выпуск Go — точный (R1.8.1): golang:1.27 указывал бы на тот выпуск, что
# закэширован у сборщика, а исправления бюллетеней (GO-2026-6599…6617 —
# go1.27.2, GO-2026-6809 — go1.27.3) приходят патч-выпусками. Версия
# совпадает со строкой toolchain в go.mod; образ golang задаёт
# GOTOOLCHAIN=local и её не читает.
FROM --platform=$BUILDPLATFORM golang:1.27.3 AS build

WORKDIR /src

# Зависимости — отдельным слоем: при правке кода он берётся из кэша.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev

# CGO_ENABLED=0 — статическая компоновка, обязательное условие distroless
# static (О-5). -trimpath убирает пути машины сборки из бинаря.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
        -o /out/alveola ./cmd/alveola

# Веб-клиент (R0.10.5): сборка apps/web/dist в том же образе, что сервер
# API, — SPA и PWA раздаёт клиентский слушатель (http.web_dir=/web), и
# выкат меняет клиент и API вместе. Собирается на платформе сборщика:
# результат (HTML, JS, CSS) от архитектуры не зависит. Node.js 22 и pnpm
# из поля packageManager (corepack) — как в CI (00-conventions.md,
# раздел 3.3).
FROM --platform=$BUILDPLATFORM node:22-alpine AS web

WORKDIR /src
ENV TURBO_TELEMETRY_DISABLED=1
RUN corepack enable

# Зависимости — отдельным слоем по lock-файлу.
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml turbo.json tsconfig.base.json ./
COPY apps/web/package.json apps/web/
COPY packages/api-client/package.json packages/api-client/
COPY packages/domain/package.json packages/domain/
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile

COPY apps/web apps/web
COPY packages packages
RUN pnpm run build

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/alveola /alveola
COPY --from=web /src/apps/web/dist /web

# Пользователь nonroot (UID 65532) задан и в базовом образе; явная
# строка делает требование видимым и проверяемым сканером конфигурации.
USER nonroot:nonroot

ENTRYPOINT ["/alveola"]
