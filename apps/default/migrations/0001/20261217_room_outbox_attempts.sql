-- Copyright 2023-2026 Ant Investor Ltd
--
-- Licensed under the Apache License, Version 2.0 (the "License").
--
-- The outbox relay tracks failures per row so a row it cannot finish backs off
-- and is eventually given up on, instead of being retried (and fanned out)
-- forever at the head of the queue. emitted records that the row already
-- reached the delivery pipeline, so retrying its room fact never re-delivers.
ALTER TABLE room_outbox ADD COLUMN IF NOT EXISTS emitted boolean NOT NULL DEFAULT false;
ALTER TABLE room_outbox ADD COLUMN IF NOT EXISTS attempts integer NOT NULL DEFAULT 0;
ALTER TABLE room_outbox ADD COLUMN IF NOT EXISTS last_error text NOT NULL DEFAULT '';
ALTER TABLE room_outbox ADD COLUMN IF NOT EXISTS next_attempt_at bigint NOT NULL DEFAULT 0;

