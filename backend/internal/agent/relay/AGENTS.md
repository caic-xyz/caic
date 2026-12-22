# Container Process Relay

Read the header of `relay_v2.py` for its modes, shutdown protocol, and
restart flows before changing the relay.

## Relay versions

Apply the compatibility policy beside [`ScriptV2`](embed.go) before changing
relay contracts. Version physical logs, live protocol, and launch CLI
independently. Do not create a new frozen script because a refactor is large.
Its records are the same in physical task-log formats v3 and v4; reject other
metadata header versions. `testdata/` pins the record bytes and the numstat
parsing that the relay and the Go backend must share: change both sides with it.

`relay_v2.py` is the maintained relay. Fix relay behavior there and cover it in
`test_relay_v2.py`.
