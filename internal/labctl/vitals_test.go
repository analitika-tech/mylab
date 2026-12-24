package labctl

import "testing"

// worker vitals lists the filesystems by their paths, and the missing
// volumes by their names (#204).
func TestWorkerVitals(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	const worker = "01a25eb5-0000-7000-8000-0000000000a1"
	m.json("GET /projects/"+projectID+"/workers/"+worker+"/vitals", `{"received_at":"2026-12-17T10:00:00Z","age_ms":10,
"collected_at":"2026-12-17T10:00:00Z","uptime_seconds":86400,"cpu":{"cores":2,"percent":10,"load1":0.1,"load5":0.1,"load15":0.1},
"memory":{"total":1024,"used":512,"available":512},"swap":{"total":0,"used":0},
"filesystems":[{"path":"/","total":100,"used":10,"free":90,"device":"/dev/sda1","type":"ext4","docker_data_root":true},
{"path":"/srv/media-cluster","total":400,"used":300,"free":100,"device":"/dev/sdb","type":"ext4","docker_data_root":false}],
"missing_volumes":[{"name":"media_config","stack":"media","device":"/srv/media-cluster/config"}],
"network":null,"interfaces":null,"interfaces_omitted":null,"containers":{"running":1,"total":2},"errors":[]}`)
	u.check(0, []string{"worker", "vitals", worker}, "Filesystems:      /, /srv/media-cluster\n",
		"Missing volumes:  media_config\n")
	u.check(0, []string{"worker", "vitals", worker, "-o", "json"}, `"path":"/srv/media-cluster"`)
}
