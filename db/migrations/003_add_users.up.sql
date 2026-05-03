CREATE TABLE users (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    cognito_sub  TEXT        NOT NULL UNIQUE,
    email        TEXT        NOT NULL UNIQUE,
    confirmed_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
