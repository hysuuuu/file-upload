#!/bin/bash

echo "Starting stress test on K8s API Server (Target: Trigger HPA Auto-scaling)"
echo "Press Ctrl+C to stop the stress test at any time"
echo "--------------------------------------------------------"
echo "   Recommendation: Open another terminal and run the following command to monitor Pods:"
echo "   kubectl get hpa -n file-upload -w"
echo "   (Watch the REPLICAS count scale from 2 up to 5)"
echo "--------------------------------------------------------"
echo "Sending massive amounts of requests to http://localhost:8080/healthz ..."

# Set concurrency level (Spawns 20 background processes to bombard the API)
CONCURRENCY=20

for i in $(seq 1 $CONCURRENCY); do
  # Run infinite curl loops in the background
  # -s for silent mode, -o /dev/null to discard output
  while true; do curl -s -o /dev/null http://localhost:8080/healthz; done &
done

# Wait for all background jobs (will wait indefinitely until Ctrl+C)
wait
