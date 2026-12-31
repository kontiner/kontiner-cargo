-- Which applications may call an application inside the cluster. By Box and not
-- by name, so that a new application with an old name may not.
CREATE TABLE application_callers (
	application text NOT NULL REFERENCES applications (box) ON DELETE CASCADE,
	caller      text NOT NULL REFERENCES applications (box) ON DELETE CASCADE,
	PRIMARY KEY (application, caller)
);
CREATE INDEX application_callers_caller ON application_callers (caller);
