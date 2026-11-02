-- Addresses exempt from the per-address sign-in lockout. The per-account lockout
-- still applies to them. The private ranges are seeded so a home network is not
-- locked out of its own server; they are ordinary rows an admin can remove.
CREATE TABLE login_allowlist (
    cidr       TEXT PRIMARY KEY,
    note       TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

INSERT INTO login_allowlist (cidr, note, created_at) VALUES
    ('127.0.0.0/8',    'loopback',                 0),
    ('::1/128',        'loopback',                 0),
    ('10.0.0.0/8',     'private network',          0),
    ('172.16.0.0/12',  'private network',          0),
    ('192.168.0.0/16', 'private network',          0),
    ('fc00::/7',       'private network (IPv6)',   0);
