# 네 구성 요소의 이미지를 이 파일 하나로 만듭니다.
#   docker build --target <agent|collector|detector|dashboard> -t failure-detector/<이름>:<태그> .

# 빌드 단계와 실행 단계를 나눕니다(multi-stage). 최종 이미지에는 빌드 도구와 소스가 남지 않습니다.

# 1단계: 정적 바이너리 빌드. CGO를 끄면 C 라이브러리 없이 distroless static 이미지에서 실행됩니다.
FROM golang:1.27.3 AS build
WORKDIR /src
# 의존성 목록만 먼저 복사해, 코드만 바뀌면 아래 다운로드 결과를 다시 씁니다.
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY proto ./proto
# 네 프로그램을 차례로 빌드해 /out에 두고, 하나라도 실패하면 멈춥니다.
# --mount=type=cache: Go 빌드 캐시를 남겨 두어 코드를 고친 뒤 다시 빌드할 때 바뀐 패키지만 컴파일합니다.
# -trimpath: 바이너리에 빌드 환경의 파일 경로를 남기지 않습니다.
# -ldflags="-s -w": 심볼 표와 디버그 정보를 빼서 바이너리를 작게 합니다.
RUN --mount=type=cache,target=/root/.cache/go-build \
    for c in agent collector detector dashboard; do \
      CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/$c ./cmd/$c || exit 1; \
    done

# 2단계: 구성 요소별 실행 이미지. --target으로 하나를 고릅니다.
# distroless static은 셸과 패키지 관리자 없이 실행에 필요한 최소 파일만 담은 이미지입니다.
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
