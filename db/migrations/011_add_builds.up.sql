CREATE TABLE builds (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    game       TEXT        NOT NULL,
    version    TEXT        NOT NULL,
    image      TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (game, version)
);
