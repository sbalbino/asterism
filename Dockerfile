# syntax=docker/dockerfile:1
FROM golang:1.27 AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/asterism-server ./cmd/asterism-server
# Empty data directory owned by the unprivileged user, so a fresh volume is writable.
RUN mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/asterism-server /asterism-server
COPY --from=build --chown=65532:65532 /out/data /data
USER nonroot:nonroot
ENV ASTERISM_DATA_DIR=/data
VOLUME /data
EXPOSE 8443 8444
ENTRYPOINT ["/asterism-server"]
CMD ["serve"]
