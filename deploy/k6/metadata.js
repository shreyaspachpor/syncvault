// Load test for the metadata RPCs (spec target: p95 under 100 ms at 200 requests/s).
//
//   k6 run deploy/k6/metadata.js                      # against http://localhost:8080 (make server)
//   k6 run -e BASE_URL=https://host -e DURATION=2m -e RATE=200 deploy/k6/metadata.js
//
// setup() registers a throwaway account and builds a small tree; the load is a mix of read-only metadata RPCs
// (ListFolder, Stat, ListChanges, GetTreeHash, GetUsage) over the Connect JSON protocol.
import http from "k6/http";
import { check } from "k6";

const BASE = __ENV.BASE_URL || "http://localhost:8080";
const RATE = Number(__ENV.RATE || 200);

export const options = {
  scenarios: {
    metadata: {
      executor: "constant-arrival-rate",
      rate: RATE,
      timeUnit: "1s",
      duration: __ENV.DURATION || "60s",
      preAllocatedVUs: 50,
      maxVUs: 400,
    },
  },
  thresholds: {
    "http_req_duration{kind:rpc}": ["p(95)<100"],
    "http_req_failed{kind:rpc}": ["rate<0.001"],
  },
  summaryTrendStats: ["avg", "med", "p(90)", "p(95)", "p(99)", "max"],
};

function call(service, method, token, body, tags) {
  const headers = { "Content-Type": "application/json" };
  if (token) headers.Authorization = `Bearer ${token}`;
  return http.post(`${BASE}/syncvault.v1.${service}/${method}`, JSON.stringify(body), { headers, tags });
}

export function setup() {
  const email = `k6-${Date.now()}-${Math.floor(Math.random() * 1e6)}@example.com`;
  const reg = call("AuthService", "Register", null, {
    email,
    password: "correct horse battery",
    displayName: "k6",
    device: { name: "k6", platform: "linux", clientVersion: "k6" },
  }, { kind: "setup" });
  if (reg.status !== 200) throw new Error(`register: ${reg.status} ${reg.body}`);
  const token = reg.json("session.accessToken");
  const folders = [];
  for (let i = 0; i < 20; i++) {
    const r = call("FileService", "CreateFolder", token, { name: `folder-${i}` }, { kind: "setup" });
    if (r.status !== 200) throw new Error(`create folder: ${r.status} ${r.body}`);
    const id = r.json("folder.id");
    folders.push(id);
    for (let j = 0; j < 5; j++) call("FileService", "CreateFolder", token, { parentId: id, name: `sub-${j}` }, { kind: "setup" });
  }
  return { token, folders };
}

export default function (d) {
  const pick = d.folders[Math.floor(Math.random() * d.folders.length)];
  const t = { kind: "rpc" };
  const n = Math.random();
  let res;
  if (n < 0.35) res = call("FileService", "ListFolder", d.token, { folderId: pick }, { ...t, rpc: "ListFolder" });
  else if (n < 0.5) res = call("FileService", "ListFolder", d.token, {}, { ...t, rpc: "ListFolderRoot" });
  else if (n < 0.65) res = call("FileService", "Stat", d.token, { fileId: pick }, { ...t, rpc: "Stat" });
  else if (n < 0.8) res = call("SyncService", "ListChanges", d.token, { sinceSeq: 0, limit: 100 }, { ...t, rpc: "ListChanges" });
  else if (n < 0.9) res = call("SyncService", "GetTreeHash", d.token, {}, { ...t, rpc: "GetTreeHash" });
  else res = call("AccountService", "GetUsage", d.token, {}, { ...t, rpc: "GetUsage" });
  check(res, { "status 200": (r) => r.status === 200 });
}
