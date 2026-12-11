# Interface web mailfilter : binaire Go statique, sans CGO.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/diyfr/imapfilter-xt"
LABEL org.opencontainers.image.description="Web UI for mailfilter decisions and configuration."
COPY --from=build /out/server /server

# Même uid que l'utilisateur du moteur : SQLite en mode WAL doit pouvoir créer le fichier -shm à côté de la base.
USER 1000:1000
ENV MAILFILTER_DB=/data/mailfilter.sqlite3 \
    MAILFILTER_RULES=/config/rules.yaml \
    MAILFILTER_LLM=/config/llm.yaml \
    MAILFILTER_ACCOUNTS=/config/accounts.yaml \
    MAILFILTER_UI_ADDR=:8080
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/server", "-healthcheck"]
ENTRYPOINT ["/server"]
