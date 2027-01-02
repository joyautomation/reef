# lab-site test plan

The prose form of `tests.yaml` (the gap report reads only the YAML). All synthetic.

| ID | Title | Covers | Mode | Checked by |
|---|---|---|---|---|
| hw-01 | BMCs answer and serials match | node1-3 | auto | Redfish read, compare serial |
| hw-02 | Firmware at baseline | node1-3 | auto | firmware inventory |
| hw-03 | BIOS baseline settings | node1-3 | auto | Bios attributes |
| net-01 | sw1 config matches intent | sw1 | auto | show running-config |
| net-02 | sw2 config matches intent | sw2 | auto | show running-config |
| net-03 | VLAN set equals the design on both switches | sw1, sw2 | auto | show vlan, as a set |
| net-04 | Trunk carries VLANs 10 and 99 | sw1, sw2 | auto | trunk lines |
| hw-04 | BMC NTP set on all nodes | node1-3 | auto | `Managers-1.json` NTP |
| site-01 | Rack layout as designed | node1-3, sw1, sw2 | manual | signed result |
| site-02 | Cabling labelled | sw2 | manual | signed result |
