# Base images are pinned by digest (SEC-53); Dependabot proposes updates.
FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:32e4116251cf38ec753a68834050bf4c973d3fd6678ffc02a0d932d1bcd4b0f3 AS build
WORKDIR /src
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build -trimpath \
      -ldflags "-s -w -X github.com/Coop25/eve-mcp/internal/config.Version=${VERSION}" \
      -o /out/eve-mcp ./cmd/eve-mcp \
 && mkdir -m 700 /out/data && mkdir -m 750 /out/run

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/eve-mcp /eve-mcp
# A new named volume takes this directory's owner, so nonroot can write to it.
COPY --from=build --chown=65532:65532 /out/data /data
# The panel's socket: only this user and its group may reach it.
COPY --from=build --chown=65532:65532 --chmod=750 /out/run /run/eve-mcp
USER 65532:65532
ENTRYPOINT ["/eve-mcp"]
