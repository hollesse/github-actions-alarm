FROM golang:1-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /github-actions-alarm .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /github-actions-alarm /github-actions-alarm
ENV DATA_DIR=/data PORT=8080
EXPOSE 8080
ENTRYPOINT ["/github-actions-alarm"]
