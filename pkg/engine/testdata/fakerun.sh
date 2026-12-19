#!/bin/sh
# A fake project runner for the engine tests. It has the shape of a real one: a long `full`
# run, and a `status` command whose last line names the run id.
#
#   fakerun.sh status
#   fakerun.sh full [SECONDS [RESULT [sameid]]]   RESULT: done (default), failed, stale
#
# State lives in ./fakerun.state (id=, phase=): tests seed it to set up the state before a run.
# Every `full` appends its id to ./fakerun.starts.
state=fakerun.state

load() {
	id=none
	phase=none
	if [ -f "./$state" ]; then . "./$state"; fi
}

save() {
	printf 'id=%s\nphase=%s\n' "$id" "$phase" > "$state.tmp" && mv "$state.tmp" "$state"
}

case $1 in
status)
	load
	case $phase in
	none) echo "STATUS no run" ;;
	running) echo "STATUS run=$id running" ;;
	done)
		echo "OK build"
		echo "OK test"
		echo "OK package"
		echo "STATUS run=$id mode=full 3/3 ok; next: done"
		;;
	stale) echo "STATUS run=$id STALE code changed since this run" ;;
	failed)
		echo "OK build"
		echo "FAIL test"
		echo "STATUS run=$id mode=full 1/3 ok; next: fix"
		;;
	esac
	;;
full)
	load
	seconds=${2:-1}
	result=${3:-done}
	if [ "$4" != sameid ]; then id=run-$$; fi
	phase=running
	save
	echo "$id" >> fakerun.starts # one line per job that really started: tests count them
	echo "run $id started"
	sleep "$seconds"
	phase=$result
	save
	echo "run $id finished: $result"
	;;
*)
	echo "usage: fakerun.sh status | full [SECONDS [RESULT [sameid]]]" >&2
	exit 64
	;;
esac
