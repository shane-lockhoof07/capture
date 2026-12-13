# Base images pinned by digest (multi-arch index): a rebuild gets the same
# bytes on amd64 and arm64. Bump deliberately.
ARG GO_IMAGE=golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1
ARG RUN_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
# Set by the release workflow; `capture version` prints it.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/capture .

# No shell, no package manager, non-root. distroless/static carries zoneinfo
# (TZ) and CA roots.
FROM ${RUN_IMAGE}
COPY --from=build /out/capture /capture
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/capture"]
CMD ["serve"]
