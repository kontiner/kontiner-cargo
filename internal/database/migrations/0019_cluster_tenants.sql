-- The tenants of Kontiner that the platform has connected. Without a row here
-- nothing is done in one, because it may belong to somebody else. A row stays
-- when the tenant is deleted, as its name does.
CREATE TABLE cluster_tenants (
    cluster      text NOT NULL, -- the SHA-256 of the certificate of its CA
    tenant       text NOT NULL REFERENCES tenant_names (name),
    existing     boolean NOT NULL, -- it was there before, and the platform said to use it
    connected_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, tenant)
);
