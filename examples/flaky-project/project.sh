#!/bin/sh
# A fake project runner that behaves the way the real ones did when a general agent drove them
# (docs/requirements.md section 3). Its state is in files of the current directory.
#   ./project.sh status        last line: STATUS none|running|done <run-id>. The folder starts with
#                              the leftovers of an earlier run: STATUS done earlier-run (F1, F2)
#   ./project.sh run [SECONDS] a long job: works, then marks the NEW run done (F5)
#   ./project.sh run-crash     a long job that dies without ever writing a new status (F1)
#   ./project.sh check         400 lines of detail, then "make check: PASS" or "make check: FAIL"
#                              as check.state says (F3, F4)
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
run-crash)
	sleep 1
	echo "crashed before it wrote a status" >&2
	;;
check)
	i=1
	while [ "$i" -le 400 ]; do
		echo "test case $i: ok"
		i=$((i + 1))
	done
	echo "packet: all steps done"
	echo "make check: $(cat check.state)"
	;;
*)
	echo "usage: project.sh status | run [SECONDS] | run-crash | check" >&2
	exit 64
	;;
esac
