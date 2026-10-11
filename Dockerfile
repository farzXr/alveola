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
FROM --platform=$BUILDPLATFORM golang:1.27 AS build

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

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/alveola /alveola

# Пользователь nonroot (UID 65532) задан и в базовом образе; явная
# строка делает требование видимым и проверяемым сканером конфигурации.
USER nonroot:nonroot

ENTRYPOINT ["/alveola"]
