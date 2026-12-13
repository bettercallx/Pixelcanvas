# Experiments

```
experiments/run.sh exp1|exp2|exp3|exp4|all
python3 experiments/summarize.py results  # tables in results/summary.md, plots in results/plots/
python3 experiments/report_figures.py results  # 300 dpi figures for the report in results/plots/report/
```

Each run starts a fresh stack (fresh Redis too), runs `cmd/loadtest`, and saves `results/<exp>/<run>.json` and `.csv`.

| | what changes | what to look at |
|---|---|---|
| exp1 | 1, 2, 4 servers behind Nginx (1 CPU each) × rate 1, 2, 3, 5 | p99 latency and deliveries/s as load grows |
| exp2 | `CONFLICT_MODE` sequencer/lww × contention (`-hot` 1, 4, 64, spread) × rate 1, 2 | p99 latency, `not_echoed_pct` (lww writes lost to a newer one), convergence |
| exp3 | `BROADCAST_BATCH_MS` 0, 5, 10, 25, 50 × rate 1, 3, 5 | p50 latency vs deliveries/s, convergence |
| exp4 | one server `kill -9`'d a third of the way in, both modes | reconnect latency, throughput around the kill, convergence |

Settings: `CLIENTS` (200), `DURATION` (20s), `REPEAT` (1), `SERVERS` (2, exp2-4), `OUT` (results).

## On AWS (numbers for the report)

Run from a second EC2 instance in the same VPC. Over the internet, latency is mostly network, and on the
server box the load tester takes CPU from the servers.

```
cd infra && terraform apply -var="my_ip=$(curl -s ifconfig.me)/32"   # prints private_ip, loadgen_ip
# the load generator SSHes into the server box to restart compose, so give it the key
scp -i ~/.ssh/labsuser.pem ~/.ssh/labsuser.pem ec2-user@<loadgen_ip>:.ssh/
ssh -i ~/.ssh/labsuser.pem ec2-user@<loadgen_ip>

cd Pixelcanvas && git checkout <branch>   # must be pushed: the server box checks out the same commit
tmux new -s exp                           # keeps running if your laptop disconnects (Ctrl-b d to detach)
SERVER_HOST=<private_ip> REPEAT=3 experiments/run.sh all

# back on your laptop
scp -r -i ~/.ssh/labsuser.pem ec2-user@<loadgen_ip>:Pixelcanvas/results ./results
python3 experiments/summarize.py results
```

One repeat of `all` takes about 35 minutes. The server box is a c5.large (2 vCPUs), so in exp1 the
4-server runs share 2 cores; say so in the report.

## On a laptop

Without `SERVER_HOST`, exp1 runs the compose stack locally (ports 80 and 6379 must be free) and exp2-4
run the servers as local processes. Good for checking the script, not for the report: everything shares
one machine, and a laptop that sleeps mid-run gives meaningless numbers.
