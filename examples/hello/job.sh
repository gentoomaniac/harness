#!/bin/sh
# A fake project runner for the hello example.
#   ./job.sh run [SECONDS]   works for that long, then finishes
#   ./job.sh status          last line: STATUS none|running|done <run-id>
# Its state is in job.id and job.done in the current directory.
case $1 in
status)
	if [ -f job.done ]; then
		echo "STATUS done $(cat job.id)"
	elif [ -f job.id ]; then
		echo "STATUS running $(cat job.id)"
	else
		echo "STATUS none -"
	fi
	;;
run)
	rm -f job.done
	echo "run-$$" > job.id
	sleep "${2:-1}"
	touch job.done
	echo "finished $(cat job.id)"
	;;
*)
	echo "usage: job.sh run [SECONDS] | status" >&2
	exit 64
	;;
esac
