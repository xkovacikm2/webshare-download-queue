FROM node:24-bookworm-slim AS ui
WORKDIR /src/web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26.11-bookworm AS build
WORKDIR /src/server
COPY server/go.* ./
RUN go mod download
COPY server/ ./
COPY --from=ui /src/server/internal/webui/dist ./internal/webui/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/webshare-download-queue

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
EXPOSE 8080
ENTRYPOINT ["/app"]
CMD ["serve"]
