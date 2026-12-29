FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /llmlatch .

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /llmlatch /llmlatch
ENV LLMLATCH_CONFIG=/etc/llmlatch/config.yaml
EXPOSE 8484
ENTRYPOINT ["/llmlatch"]
CMD ["serve"]
