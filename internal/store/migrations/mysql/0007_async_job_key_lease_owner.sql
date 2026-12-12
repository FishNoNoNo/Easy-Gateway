-- +goose Up
-- The instance holding the provider key's concurrency slot for this task.
--
-- The slot is taken when the task is created, but any instance may claim the
-- job afterwards: polls are leased, callbacks can land anywhere, and settlement
-- follows whichever instance noticed the terminal state. Releasing the slot
-- needs the owner that was originally recorded in provider_key_leases, not the
-- id of the instance doing the releasing, so the job row has to carry it.
--
-- Before this column the release used the settling instance's own id, which
-- matched nothing on a cross-instance settle and left the slot to expire on its
-- TTL. Rows created before this migration carry '', which releases nothing.
ALTER TABLE async_jobs ADD COLUMN key_lease_owner VARCHAR(128);

-- +goose Down
ALTER TABLE async_jobs DROP COLUMN key_lease_owner;
