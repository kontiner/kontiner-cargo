# Runs PostgreSQL in a container of Kontiner, as the user postgres. The
# arguments are for the server.
set -eu
volume=/var/lib/postgresql/data
data=$volume/pgdata
server=
stopping=

# Kontiner sends SIGTERM. PostgreSQL would then wait for its clients to go, and
# be killed. With SIGINT it closes their connections and stops cleanly.
trap 'stopping=1; [ -z "$server" ] || kill -INT "$server"' TERM INT

if [ ! -e "$data" ]; then
	# In another directory, so that a start that is interrupted leaves nothing
	# that looks finished.
	rm -rf "$volume/new"
	# The builtin locale sorts in the same way in every version of the image.
	initdb -D "$volume/new" --username=postgres --auth-local=peer --auth-host=scram-sha-256 \
		--encoding=UTF8 --locale=C --locale-provider=builtin --builtin-locale=C.UTF-8 --data-checksums
	echo 'host all all all scram-sha-256' >>"$volume/new/pg_hba.conf"
	# The application owns its database, and is no superuser. The password has
	# only letters and digits. One line is one command here.
	postgres --single -D "$volume/new" -c exit_on_error=on -c log_min_error_statement=panic postgres >/dev/null <<-END
		CREATE ROLE app LOGIN PASSWORD '$(cat /run/secrets/credentials/password)'
		CREATE DATABASE app OWNER app
	END
	sync
	[ -z "$stopping" ] || exit 0
	mv "$volume/new" "$data"
fi

# Kontiner asks over HTTP whether an instance is ready.
while :; do
	nc -lk -p 8081 -e sh /etc/kontiner-cargo/ready.sh || true
	sleep 1
done &

postgres -D "$data" -c "listen_addresses=*" "$@" &
server=$!
[ -z "$stopping" ] || kill -INT "$server"
code=0
wait "$server" || code=$?
while kill -0 "$server" 2>/dev/null; do # a signal ended the wait
	code=0
	wait "$server" || code=$?
done
exit "$code"
