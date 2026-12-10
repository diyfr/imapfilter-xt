# ==============================================================================
# Étape 1 : Compilation d'imapfilter et de lyaml (avec Lua 5.4)
# ==============================================================================
FROM alpine:3.25 AS builder

# Installation des outils de compilation et des en-têtes (-dev)
RUN apk add --no-cache \
    build-base \
    git \
    lua5.4-dev \
    luarocks5.4 \
    pcre2-dev \
    openssl-dev \
    yaml-dev

# 1. Compilation et installation d'imapfilter dans /usr/local v2.8.7
WORKDIR /build
RUN git clone --depth 1 https://github.com/lefcha/imapfilter.git && \
    cd imapfilter && \
    git checkout "89be8b4" && \
    make -C src \
        PREFIX=/usr/local \
        INCDIRS="-I/usr/include/lua5.4" \
        LIBDIRS="-L/usr/lib/lua5.4" \
        LIBLUA="-llua" \
        all && \
    make -C src PREFIX=/usr/local install

# 2. Compilation et installation de lyaml via LuaRocks dans /usr/local
RUN if command -v luarocks-5.4 >/dev/null 2>&1; then \
        luarocks-5.4 install --tree=/usr/local lyaml; \
    else \
        luarocks --lua-version=5.4 install --tree=/usr/local lyaml; \
    fi

# ==============================================================================
# Étape 2 : Image finale minimale d'exécution
# ==============================================================================
FROM alpine:3.25

LABEL org.opencontainers.image.source="https://github.com/diyfr/imapfilter-xt"
LABEL org.opencontainers.image.description="Self-hosted email filtering service powered by imapfilter with external config and history database support."
LABEL org.opencontainers.image.licenses="MIT"

# Installation uniquement des bibliothèques d'exécution (incluant lua5.4-lsqlite3)
RUN apk add --no-cache \
    lua5.4 \
    lua5.4-libs \
    lua5.4-lsqlite3 \
    pcre2 \
    libssl3 \
    libcrypto3 \
    yaml \
    openssl \
    curl \
    ca-certificates

# Copie du binaire imapfilter, de ses scripts système et du module lyaml compilé
COPY --from=builder /usr/local/bin/imapfilter /usr/local/bin/imapfilter
COPY --from=builder /usr/local/share/imapfilter /usr/local/share/imapfilter
COPY --from=builder /usr/local/share/lua/5.4 /usr/local/share/lua/5.4
COPY --from=builder /usr/local/lib/lua/5.4 /usr/local/lib/lua/5.4

# Configuration globale des chemins Lua 5.4 (évite d'avoir à modifier package.path dans config.lua)
ENV LUA_PATH="/usr/local/share/lua/5.4/?.lua;/usr/local/share/lua/5.4/?/init.lua;/usr/share/lua/5.4/?.lua;/usr/share/lua/5.4/?/init.lua;;" \
    LUA_CPATH="/usr/local/lib/lua/5.4/?.so;/usr/lib/lua/5.4/?.so;;"

# Vérification rapide à la construction de l'image
RUN imapfilter -V && \
    lua5.4 -e 'local yaml = require("lyaml"); local sqlite = require("lsqlite3"); assert(yaml.load("test: true")); assert(sqlite.open_memory()); print("Modules Lua opérationnels")'

# Création d'un utilisateur non-root dédié
RUN adduser -D -h /home/imapfilter imapfilter
WORKDIR /home/imapfilter
# Copie des scripts
COPY . .
RUN chmod +x /home/imapfilter/entrypoint.sh /home/imapfilter/bin/imap_status.sh /home/imapfilter/bin/healthcheck.sh && \
    mkdir -p /home/imapfilter/data \
             /home/imapfilter/config && \
    chown -R imapfilter:imapfilter /home/imapfilter

USER imapfilter
# Configuration des variables d'environnement par défaut
ENV MAILFILTER_ROOT="/home/imapfilter" \
    MAILFILTER_DB="/home/imapfilter/data/mailfilter.sqlite3" \
    MAILFILTER_ENGINE="/home/imapfilter/bin/mailfilter.lua" \
    MAILFILTER_ACCOUNTS="/home/imapfilter/config/accounts.yaml" \
    MAILFILTER_RULES="/home/imapfilter/config/rules.yaml" \
    MAILFILTER_APPLY="false" \
    MAILFILTER_INTERVAL=600 \
    MAILFILTER_BACKOFF_MAX=3600 \
    MAILFILTER_MAX_MOVES=200 \
    MAILFILTER_MAX_FETCH=500 \
    MAILFILTER_RETENTION_DAYS=90 \
    MAILFILTER_LOG_RETENTION_DAYS=30

VOLUME ["/home/imapfilter/data", "/home/imapfilter/config"]

HEALTHCHECK --interval=60s --timeout=5s --start-period=300s --retries=3 CMD ["/home/imapfilter/bin/healthcheck.sh"]

ENTRYPOINT ["/home/imapfilter/entrypoint.sh"]
