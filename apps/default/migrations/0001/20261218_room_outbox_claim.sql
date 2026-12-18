-- Copyright 2023-2026 Ant Investor Ltd
--
-- Licensed under the Apache License, Version 2.0 (the "License").
--
-- Every replica runs the outbox relay. A relay pass claims its rows with a
-- conditional update (claim_token + next_attempt_at lease) before relaying
-- them, so two replicas never fan the same row out.
ALTER TABLE room_outbox ADD COLUMN IF NOT EXISTS claim_token varchar(50) NOT NULL DEFAULT '';
