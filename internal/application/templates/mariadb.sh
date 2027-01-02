# Runs MariaDB in a container of Kontiner, as the user mysql. The arguments are
# for the server.
set -eu
volume=/var/lib/mysql
data=$volume/data

if [ ! -e "$data" ]; then
	# In another directory, so that a start that is interrupted leaves nothing
	# that looks finished.
	rm -rf "$volume/new"
	# With --force it also runs where no name can be looked up, not even
	# localhost, as in a container of Kontiner.
	mariadb-install-db --no-defaults --force --datadir="$volume/new" --skip-test-db --auth-root-authentication-method=socket >/tmp/init.log 2>&1 ||
		{ cat /tmp/init.log; exit 1; }
	# The application owns its database, and has no other rights. The password
	# has only letters and digits.
	mariadbd --no-defaults --datadir="$volume/new" --bootstrap <<-END
		FLUSH PRIVILEGES;
		CREATE DATABASE app CHARACTER SET utf8mb4;
		CREATE USER app@'%' IDENTIFIED BY '$(cat /run/secrets/credentials/password)';
		GRANT ALL ON app.* TO app@'%';
	END
	sync
	mv "$volume/new" "$data"
fi

perl /etc/kontiner-cargo/ready.pl perl /etc/kontiner-cargo/port.pl 3306 &
exec mariadbd --no-defaults --datadir="$data" --socket=/tmp/mariadb.sock --bind-address=0.0.0.0 --skip-name-resolve \
	--character-set-server=utf8mb4 "$@"
