#!/bin/sh
set -e

echo "simple-feature-installed" > /tmp/simple-feature-installed.txt

# Verify we're running in a multi-stage build by checking if the feature was installed correctly
if [ -f "/tmp/simple-feature-installed.txt" ]; then
    echo "Feature installed successfully"
fi
