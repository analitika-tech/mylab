-- Instance metadata: named values about this installation of the master.
--
--   instance_id  the instance's ID, a UUIDv7
--   created_at   when the instance was created, in milliseconds since the
--                Unix epoch, as every time is stored (DESIGN §8)

-- +goose Up
CREATE TABLE instance_metadata (
    name  TEXT NOT NULL PRIMARY KEY,
    value TEXT NOT NULL
) STRICT;

INSERT INTO instance_metadata (name, value)
VALUES ('created_at', CAST(CAST(unixepoch('subsec') * 1000 AS INTEGER) AS TEXT));

-- A UUIDv7 (RFC 9562): the 48-bit creation time, the version 7, 12 random
-- bits, the variant 10 and 62 random bits.
INSERT INTO instance_metadata (name, value)
SELECT 'instance_id',
       substr(t, 1, 8) || '-' || substr(t, 9, 4) || '-7' || substr(r, 1, 3) || '-' ||
       substr('89ab', (instr('0123456789abcdef', substr(r, 4, 1)) - 1) % 4 + 1, 1) ||
       substr(r, 5, 3) || '-' || substr(r, 8, 12)
FROM (
    SELECT printf('%012x', CAST(value AS INTEGER)) AS t, lower(hex(randomblob(10))) AS r
    FROM instance_metadata
    WHERE name = 'created_at'
);
