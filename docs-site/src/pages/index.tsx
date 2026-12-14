import type {ReactNode} from 'react';
import Link from '@docusaurus/Link';
import Layout from '@theme/Layout';
import Heading from '@theme/Heading';
import {JourneyCards, type JourneyCardItem} from '@site/src/components/JourneyCards';
import {
  ConsolePreview,
  InstallSnippet,
  WorkflowShowcase,
} from '@site/src/components/HomeShowcase';
import styles from './index.module.css';

const HERO_GOALS: JourneyCardItem[] = [
  {
    icon: 'quotaplex',
    eyebrow: 'Quotas',
    title: 'Set different allowances',
    description:
      'Choose who shares a budget, set the reset window and preview which limits apply.',
    to: '/docs/guides/quotaplex',
    meta: 'aiplex budgets create',
  },
  {
    icon: 'access-point',
    eyebrow: 'Services',
    title: 'Route a model request',
    description:
      'Put OpenAI, Anthropic, Gemini or a self-hosted OpenAI-compatible endpoint behind one team URL.',
    to: '/docs/guides/llmplex',
    meta: 'aiplex llm providers',
  },
  {
    icon: 'clientplex',
    eyebrow: 'Clients',
    title: 'Connect a coding tool',
    description:
      'Preview local settings for Claude Code, Codex, Gemini CLI, Antigravity or Branchyard before changing any files.',
    to: '/docs/getting-started/connect-client',
    meta: 'aiplex connect',
  },
  {
    icon: 'identity',
    eyebrow: 'Identity',
    title: 'Identify people and agents',
    description:
      'Use verified group membership for team budgets and bind workload identities to agent registrations.',
    to: '/docs/guides/identity',
    meta: 'aiplex whoami',
  },
];

export default function Home(): ReactNode {
  return (
    <Layout
      title="Set AI quotas once. Use them across providers."
      description="One control plane for managed and self-hosted AI. Route model and tool calls, keep provider keys off laptops and trace usage to each person or agent."
    >
      <main className={styles.home}>
        <section className={styles.hero} aria-labelledby="hero-title">
          <div className={styles.heroCopy}>
            <span className={styles.eyebrow}>Open source · Apache 2.0</span>
            <Heading as="h1" id="hero-title">
              Set AI quotas once. <span>Use them across providers.</span>
            </Heading>
            <p className={styles.subtitle}>
              One control plane for managed and self-hosted AI. Route model and tool calls,
              keep provider keys off laptops and trace usage to each person or agent.
            </p>
            <p className={styles.boundary}>
              Give engineering <strong>$500 a month</strong>, a developer <strong>100 requests an hour</strong>
              {' '}and a CI agent <strong>10 calls a minute</strong>. Limits apply to calls routed through AIPlex.
            </p>
            <div className={styles.actions}>
              <Link className={styles.primary} to="/docs/getting-started/local-development">
                Try it in 5 minutes
              </Link>
              <Link className={styles.secondary} to="/docs/guides/quotaplex">
                Set custom quotas <span aria-hidden="true">→</span>
              </Link>
            </div>
          </div>

          <div className={styles.heroInstall}>
            <InstallSnippet />
          </div>
        </section>

        <section className={styles.section} aria-labelledby="goals-heading">
          <div className={styles.sectionHeader}>
            <Heading as="h2" id="goals-heading">
              Start with your goal
            </Heading>
            <p>
              Start with mock services. Connect your own models, MCP tools or agents when you’re ready.
            </p>
          </div>
          <JourneyCards items={HERO_GOALS} columns={4} ariaLabel="Start with your goal" />
        </section>

        <section className={styles.section} aria-labelledby="workflows-heading">
          <div className={styles.sectionHeader}>
            <Heading as="h2" id="workflows-heading">
              See it in action
            </Heading>
            <p>
              Test a budget and a fallback route locally. For Branchyard jobs, use a separate{' '}
              <Link to="/docs/library/sandboxplex">sandbox policy</Link> to cap CPU, memory and scratch space.
            </p>
          </div>
          <WorkflowShowcase />
        </section>

        <section className={styles.section} aria-labelledby="console-heading">
          <div className={styles.sectionHeader}>
            <Heading as="h2" id="console-heading">
              One Console for developers and operators
            </Heading>
            <p>
              The CLI, API server and Console ship in one binary. Open the local Console to
              inspect budgets, usage and route decisions.
            </p>
          </div>
          <ConsolePreview />
        </section>

        <nav className={styles.shortcuts} aria-label="Keep exploring">
          <Link to="/docs/guides">All user guides</Link>
          <Link to="/docs/reference/cli">CLI reference</Link>
          <Link to="/docs/reference/sdk">SDKs (Go · TS · Python)</Link>
          <Link to="/docs/getting-started/install-platform">Deploy to Google Cloud</Link>
          <Link to="/docs/library/project-status">Project status & boundaries</Link>
        </nav>
      </main>
    </Layout>
  );
}
