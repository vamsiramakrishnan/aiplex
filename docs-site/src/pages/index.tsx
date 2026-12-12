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
    icon: 'clientplex',
    eyebrow: 'Developers',
    title: 'Connect a coding tool',
    description:
      'Wire Claude Code, Codex, Gemini CLI, Antigravity, or Branchyard cleanly with dry-run previews and automatic backups.',
    to: '/docs/getting-started/connect-client',
    meta: 'aiplex connect --write',
  },
  {
    icon: 'access-point',
    eyebrow: 'Team leads',
    title: 'Publish team models & tools',
    description:
      'Put one stable access point in front of model surfaces, MCP tool servers, shared skills, and agents.',
    to: '/docs/guides/access-points',
    meta: 'aiplex access-points create',
  },
  {
    icon: 'quotaplex',
    eyebrow: 'Spend & safety',
    title: 'Cap spend & enforce policy',
    description:
      'Share USD or request budgets across models and tools, restrict frontier models by group, and redact PII before dispatch.',
    to: '/docs/guides/quotaplex',
    meta: 'aiplex budgets & policies',
  },
  {
    icon: 'identity',
    eyebrow: 'IT & security',
    title: 'Roll out SSO & managed laptops',
    description:
      'Authenticate engineers via Google Workspace, Entra, or Okta and export zero-secret Jamf, Intune, or Chrome MDM bundles.',
    to: '/docs/guides/identity',
    meta: 'aiplex identity & mdm',
  },
];

export default function Home(): ReactNode {
  return (
    <Layout
      title="One control plane for your team's AI tools, models, and budgets"
      description="Connect Claude Code, Codex, Gemini CLI, MCP servers, and models through one stable access point with SSO, shared budgets, hooks, and audit trails."
    >
      <main className={styles.home}>
        <section className={styles.hero} aria-labelledby="hero-title">
          <div className={styles.heroCopy}>
            <span className={styles.eyebrow}>Open source · Apache 2.0</span>
            <Heading as="h1" id="hero-title">
              One control plane for your team’s AI tools, models, and budgets.
            </Heading>
            <p className={styles.subtitle}>
              Give engineers one URL for OpenAI, Anthropic, Gemini, MCP tools, shared skills, and
              agents. Sign in with your corporate IdP, set shared spend caps, block sensitive data,
              and trace every call without writing raw keys onto developer laptops.
            </p>
            <div className={styles.actions}>
              <Link className={styles.primary} to="/docs/getting-started/local-development">
                5-minute quickstart
              </Link>
              <Link className={styles.secondary} to="/docs/getting-started/connect-client">
                Connect your coding tool <span aria-hidden="true">→</span>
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
              Running parallel jobs in Branchyard? <Link to="/docs/getting-started/connect-client?client=branchyard#choose-your-coding-tool">Connect your repository</Link>
              {' '}or <Link to="/docs/library/sandboxplex">set a limit on concurrent sandboxes</Link>.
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
              Start with the local stack to try mock models and tools. For a team deployment,
              check the active context before changing policy.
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
              The single <code>aiplex</code> binary embeds the web Console alongside the CLI and API
              server. Screenshots below come from the local mock stack; missing counters stay
              honestly labeled as <code>unknown</code>, never zero.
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
