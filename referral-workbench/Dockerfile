# One image holds the application (API and built UI) and the mock platform used for local runs.

FROM node:24-bookworm-slim AS ui
WORKDIR /app
RUN npm install --global pnpm@11.25.0
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY index.html tsconfig.json vite.config.ts ./
COPY src ./src
COPY tests ./tests
RUN pnpm build

FROM golang:1.27-bookworm AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/workbench ./cmd/mockplatform

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=server /out/ ./
COPY --from=ui /app/dist ./dist
ENV HOST=0.0.0.0 PORT=3000
USER 1000:1000
EXPOSE 3000
CMD ["/app/workbench"]
