# hago container image: FROM scratch with the static binary, CA
# certificates and (embedded) time zones. Build with `make image`, which
# fetches the frontend first: the build embeds internal/frontend/dist.
#
#   mkdir -p config  # podman and docker do not create bind mount sources
#   podman run -v ./config:/config --network host hago

ARG GO_VERSION=1.27.4

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS build
ARG TARGETOS TARGETARCH VERSION=dev BUILD_DATE=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN test -f internal/frontend/dist/index.html || { echo "no frontend: run make frontend" >&2; exit 1; }
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
	-ldflags "-s -w -X main.Version=$VERSION -X main.BuildDate=$BUILD_DATE" -o /hago ./cmd/hago
RUN mkdir -m 1777 /empty-tmp

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /empty-tmp /tmp
COPY --from=build /hago /hago
VOLUME /config
EXPOSE 8123
ENTRYPOINT ["/hago"]
CMD ["run", "/config"]
