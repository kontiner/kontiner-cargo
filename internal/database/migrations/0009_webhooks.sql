-- Events that the website was not told yet. A row is deleted once it was.
CREATE TABLE webhooks (
	id           text PRIMARY KEY,
	type         text NOT NULL,
	body         text NOT NULL, -- as it is sent, so that every attempt sends the same
	created_at   timestamptz NOT NULL DEFAULT now(),
	-- For the senders: when the next attempt is due, how many failed, and which
	-- sender does it now.
	due_at       timestamptz NOT NULL DEFAULT now(),
	attempts     integer NOT NULL DEFAULT 0,
	lease        text,
	leased_until timestamptz
);

CREATE INDEX webhooks_due ON webhooks (due_at);

-- Whether the website was told that the volume is almost full. Off again once
-- there is room, so that it is told once each time.
ALTER TABLE databases ADD COLUMN volume_warned boolean NOT NULL DEFAULT false;
