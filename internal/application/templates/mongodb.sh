# Runs MongoDB in a container of Kontiner, as the user mongodb. The arguments
# are for the server.
set -eu
volume=/data/db
data=$volume/data
export HOME=/tmp

if [ ! -e "$data" ]; then
	# In another directory, so that a start that is interrupted leaves nothing
	# that looks finished.
	rm -rf "$volume/new"
	mkdir "$volume/new"
	# Only inside the container, until it has the user.
	mongod --dbpath "$volume/new" --bind_ip 127.0.0.1 --port 27018 --unixSocketPrefix /tmp --fork --logpath /tmp/init.log >/dev/null ||
		{ cat /tmp/init.log; exit 1; }
	# The application has only its database. From a file, so that the password is
	# in no list of processes.
	cat >/tmp/init.js <<-'END'
		const password = fs.readFileSync('/run/secrets/credentials/password', 'utf8').trim()
		db.getSiblingDB('app').createUser({ user: 'app', pwd: password, roles: [{ role: 'dbOwner', db: 'app' }] })
	END
	mongosh --quiet --port 27018 /tmp/init.js >/dev/null
	mongod --dbpath "$volume/new" --shutdown >/dev/null
	sync
	mv "$volume/new" "$data"
fi

perl /etc/kontiner-cargo/ready.pl perl /etc/kontiner-cargo/port.pl 27017 &
exec mongod --dbpath "$data" --bind_ip 0.0.0.0 --unixSocketPrefix /tmp --auth "$@"
