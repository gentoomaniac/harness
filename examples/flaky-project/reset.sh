#!/bin/sh
# Puts the folder into the state the sheets start from: a finished earlier job (job.id and
# job.done) and a check that fails. The state files are not tracked, so a copy (or a run in
# place) never dirties the repository; run this after copying the folder, and again to repeat a
# scenario.
echo earlier-run > job.id
: > job.done
echo FAIL > check.state
