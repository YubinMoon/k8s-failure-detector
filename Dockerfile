# 네 구성 요소의 이미지를 이 파일 하나로 만듭니다.
#   docker build --target <agent|collector|detector|dashboard> -t failure-detector/<이름>:<태그> .

# 1단계: 정적 바이너리 빌드. CGO를 끄면 C 라이브러리 없이 distroless static 이미지에서 실행됩니다.
FROM golang:1.27.3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY proto ./proto
# 빌드 캐시를 남겨 두어 코드를 고친 뒤 다시 빌드할 때 바뀐 패키지만 컴파일합니다.
RUN --mount=type=cache,target=/root/.cache/go-build \
    for c in agent collector detector dashboard; do \
      CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/$c ./cmd/$c || exit 1; \
    done

# 2단계: 구성 요소별 실행 이미지
# Agent는 노드의 /proc를 읽기 위해 root로 실행합니다(권한은 매니페스트에서 줄입니다).
FROM gcr.io/distroless/static-debian13 AS agent
COPY --from=build /out/agent /agent
ENTRYPOINT ["/agent"]

# 나머지는 nonroot 사용자(UID·GID 65532)로 실행합니다.
FROM gcr.io/distroless/static-debian13:nonroot AS collector
COPY --from=build /out/collector /collector
ENTRYPOINT ["/collector"]

FROM gcr.io/distroless/static-debian13:nonroot AS detector
COPY --from=build /out/detector /detector
ENTRYPOINT ["/detector"]

FROM gcr.io/distroless/static-debian13:nonroot AS dashboard
COPY --from=build /out/dashboard /dashboard
ENTRYPOINT ["/dashboard"]
