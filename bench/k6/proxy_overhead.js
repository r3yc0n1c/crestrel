import http from "k6/http";
import { check } from "k6";
import { Trend, Rate } from "k6/metrics";

const proxyOverheadMs = new Trend("crestrel_proxy_overhead_ms", true);
const errorRate = new Rate("crestrel_errors");

export const options = {
  scenarios: {
    sustained_load: {
      executor: "constant-arrival-rate",
      rate: __ENV.TARGET_RPS ? parseInt(__ENV.TARGET_RPS, 10) : 2200,
      timeUnit: "1s",
      duration: __ENV.DURATION || "10s",
      preAllocatedVUs: 64,
      maxVUs: 256,
    },
  },
  thresholds: {
    http_req_failed: ["rate<0.01"],
    crestrel_proxy_overhead_ms: ["p(95)<5.0"],
  },
};

const GATEWAY = __ENV.GATEWAY_URL || "http://127.0.0.1:18080";

const payload = JSON.stringify({
  model: "llama-3.2-3b-instruct",
  temperature: 0,
  messages: [
    { role: "user", content: "Summarize order ORD-4092 refund eligibility under SLA policy." },
  ],
});

const params = {
  headers: {
    "Content-Type": "application/json",
    "X-Crestrel-Tenant": "k6-bench",
  },
};

export default function () {
  const res = http.post(`${GATEWAY}/v1/chat/completions`, payload, params);
  const ok = check(res, { "status is 200": (r) => r.status === 200 });
  errorRate.add(!ok);
  const overheadUs = parseFloat(res.headers["X-Crestrel-Overhead-Us"] || res.headers["x-crestrel-overhead-us"] || "0");
  if (!Number.isNaN(overheadUs) && overheadUs > 0) {
    proxyOverheadMs.add(overheadUs / 1000.0);
  } else {
    proxyOverheadMs.add(res.timings.waiting);
  }
}
