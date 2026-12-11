# Run on EC2

Starts one c5.large that clones `main`

```
# Learner Lab: Start Lab, copy AWS Details credentials into ~/.aws/credentials,
# download the PEM to ~/.ssh/labsuser.pem and chmod 400 it
mv ~/Downloads/labsuser.pem ~/.ssh/labsuser.pem
chmod 400 ~/.ssh/labsuser.pem
```

```
terraform init
terraform apply -var="my_ip=$(curl -s ifconfig.me)/32"   # prints public_ip, ws_url, ssh
curl http://<public_ip>/api/chunks                       # return [{"cx":0,"cy":0}]
```

Run the load tester from inside AWS
```
ssh -i ~/.ssh/labsuser.pem ec2-user@<public_ip>
cd Pixelcanvas
docker run --rm --network host -v $PWD:/src -w /src golang:1.27-alpine \
  go run ./cmd/loadtest -servers ws://localhost/ws -clients 50 -duration 10s
CONFLICT_MODE=lww docker compose up -d --build --scale server=2   # change config: rerun compose
```

`terraform apply` also starts a second instance, the load generator, for running
`experiments/run.sh` inside AWS; see [experiments/README.md](../experiments/README.md#on-aws-numbers-for-the-report).
Skip it with `-var="loadgen=false"`.

Grafana is at the `grafana_url` output (port 3000, open only to `my_ip`).

## Admin login (history and rollback)

History and rollback need an admin login (setup and details are in the main README, "Admin login"). `.env` is not in git, so the instance doesn't get it from the clone: until you create it there, admin is off and nobody can roll back. After `terraform apply` (and again whenever you destroy and recreate the instance):

```
ssh -i ~/.ssh/labsuser.pem ec2-user@<public_ip>
cd Pixelcanvas
nano .env        # paste ADMIN_PASSWORD_HASH and SESSION_SECRET; keep the single quotes around the hash
docker compose --profile monitoring up -d --scale server=2
```

`up -d` recreates the servers with the new settings. Keep `--scale server=2` (use your `servers` value): without it Compose scales back to one server. Then log in at `http://<public_ip>/admin`.

The site is served over plain HTTP, so the admin password and cookie cross the network unencrypted. Use a password you use nowhere else.
