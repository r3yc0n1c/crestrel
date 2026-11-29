import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "Crestrel — Deterministic AI Execution Runtime & Replay Proxy",
  description:
    "Zero-trust AI agent execution plane: event-sourced time-travel DAG replay, sub-5ms PII firewall, HITL capability sandbox, and CI eval gate.",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en" className="dark">
      <body className="min-h-screen antialiased selection:bg-cyan-500/30">{children}</body>
    </html>
  );
}
