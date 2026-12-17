-- F003_org_sandhold_policy.sql - node-side cache of the org's signed SANDHOLD
-- POLICY document (GET /api/agent/sandhold-policy, orgcontract/
-- sandholdpolicy.go; private fork, 2026-12-14). No server pair: the org side
-- keeps only the document's version (org fork steps F002 / pgfork F008).
--
-- It is how an enrolled member's machine learns where the org's SandHold
-- node is and which token service issues for it, so "Connect through your
-- org" needs no hand-written settings. Single-row cache, the
-- org_display_policy (148) shape: the newest VERIFIED document, the org key
-- it verified under (the cross-rail pin) and the org it was signed for. A
-- refused, unsigned or 404 fetch never touches the row; a signed empty body
-- replaces it (the org offers no node), and `observer unenroll` clears it
-- (store.ClearIdentityBoundDocs).
--
-- NODE-LOCAL: received state, never pushed (the privacy sentinel lists it).

CREATE TABLE IF NOT EXISTS org_sandhold_policy (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    org_id        TEXT NOT NULL,
    version       INTEGER NOT NULL,
    body          TEXT NOT NULL,
    body_hash     TEXT NOT NULL,
    signature     TEXT NOT NULL,
    server_pubkey TEXT NOT NULL,
    received_at   TEXT NOT NULL
);
