-- Whether an application has an address on the internet. Those that had one
-- keep it, and a new one is private until somebody asks for it.
ALTER TABLE applications ADD COLUMN public boolean NOT NULL DEFAULT false;
UPDATE applications SET public = true WHERE subdomain IS NOT NULL AND EXISTS (SELECT FROM apps_domain);
