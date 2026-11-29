import http from "k6/http";
import { check } from "k6";

export const options = {
  vus: 16,
  duration: "5s",
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<25.0"],
  },
};

const GATEWAY = __ENV.GATEWAY_URL || "http://127.0.0.1:18080";
const prompts = [
  "How do I reset my production Postgres password?",
  "How can I reset the Postgres password in production?",
  "What is the return policy for order ORD-4092?",
  "Can I return order ORD-4092 under policy DOC-17?",
];

export default function () {
  const prompt = prompts[(__VU + __ITER) % prompts.length];
  const res = http.post(
    `${GATEWAY}/v1/chat/completions`,
    JSON.stringify({
      model: "llama-3.2-3b-instruct",
      temperature: 0,
      messages: [{ role: "user", content: prompt }],
    }),
    { headers: { "Content-Type": "application/json", "X-Crestrel-Tenant": "k6-semcache" } },
  );
  check(res, { "status is 200": (r) => r.status === 200 });
}
