#!/bin/sh
set -eu
mkdir -p outputs
cd outputs
printf 'Experiment: %s\n' "$EXPERIMENT_NAME"
printf '%s\n' "$EXPERIMENT_NAME" >experiment.txt
