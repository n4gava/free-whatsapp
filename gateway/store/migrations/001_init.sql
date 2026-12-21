-- +goose Up
CREATE TABLE accounts (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text NOT NULL,
  api_key_hash bytea NOT NULL UNIQUE,
  webhook_url text NOT NULL DEFAULT '',
  webhook_secret text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE users (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  account_id uuid NOT NULL REFERENCES accounts(id),
  email text NOT NULL UNIQUE,
  password_hash bytea NOT NULL,
  superadmin boolean NOT NULL DEFAULT false
);
CREATE TABLE devices (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  credential_hash bytea NOT NULL UNIQUE,
  agent_version text NOT NULL DEFAULT '',
  os text NOT NULL DEFAULT '',
  arch text NOT NULL DEFAULT '',
  last_seen timestamptz
);
CREATE TABLE connections (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  account_id uuid NOT NULL REFERENCES accounts(id),
  device_id uuid REFERENCES devices(id),
  name text NOT NULL,
  status text NOT NULL,
  jid text NOT NULL DEFAULT '',
  token_hash bytea UNIQUE,
  token_expires_at timestamptz,
  token_used_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE processed_events (
  event_id text PRIMARY KEY,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE processed_events, connections, devices, users, accounts;
