-- A hostname of the customer, besides the one below the domain of the
-- applications. It is free again when it is removed or its application is
-- deleted.
ALTER TABLE applications ADD COLUMN custom_domain text UNIQUE;
