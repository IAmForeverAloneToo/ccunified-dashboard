-- A machine joining again (re-imaged, or ccunified uninstalled and set up
-- again) can take the place of a machine the dashboard already has: the
-- approver picks it, and when the machine collects its upload key it takes
-- over that machine's entry, with its name, department, owner and history,
-- instead of becoming a new machine. If that machine is deleted before
-- then, the request joins as a new machine.
ALTER TABLE pairing_requests ADD COLUMN replaces_machine_id TEXT REFERENCES machines (id) ON DELETE SET NULL;
