# Redfish fixtures

One JSON bundle per hardware profile, generated from NICo's `bmc-mock` by
`hack/redfish-fixtures` (see `make redfish-fixtures`). `TestBMCMockFixtures`
replays each bundle from an `httptest` TLS server and checks that the scanner
returns exactly the serial set recorded in the test table.

## Why this is not a full crawl

The scanner reads four things and nothing else:

- `Members[].@odata.id` and `Members@odata.nextLink` on a collection,
- `SerialNumber`,
- whether `PCIeDevices` and `NetworkAdapters` are a link, an inline array, or
  absent,
- `@odata.id` on a device member.

Everything else a BMC returns — sensors, power, BIOS, part numbers,
descriptions — is dropped. A collection keeps every member whose subtree
carries a serial plus two serial-free members, because the scanner treats
members uniformly and their number proves nothing.

System resources are walked for their devices but their own `SerialNumber` is
not collected; only chassis serials are. The expected sets in the test table
reflect that.

## Bundle format

```json
{
  "source": {
    "repo": "github.com/dsx-ai-factory/infra-controller",
    "commit": "<40 hex>",
    "profile": "nvidia_dgx_h100"
  },
  "resources": {
    "/redfish/v1/Chassis": {"status": 200, "body": {"Members": []}}
  }
}
```

A request path the bundle does not record is answered with `404`, exactly as
the BMC answered during the crawl. Pagination is followed during the crawl and
merged into the first page; none of the pinned profiles paginate today.

## Regenerating

```bash
make bmc-mock                 # cargo build -p bmc-mock from $INFRA_CONTROLLER_DIR
make redfish-fixtures         # rewrite test/redfish-fixtures
make verify-redfish-fixtures  # fail when the committed bundles are stale
```

`make redfish-fixtures` runs `hack/redfish-fixtures -bmc-mock`, which starts
`bmc-mock` once per profile, crawls it, and records the checkout's `HEAD` in
`source.commit`. To capture a real host instead, point the tool at its BMC:

```bash
go run ./hack/redfish-fixtures -base https://bmc.example.com -profile my_host -out /tmp/redfish -insecure
```

Review a regenerated diff like
any other generated file: only the projected fields should change, and any
change to a serial must be matched by an edit to the expected set in
`bmc_mock_test.go`. The test never rewrites its own goldens.
