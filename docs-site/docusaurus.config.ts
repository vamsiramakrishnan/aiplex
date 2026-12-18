import {themes as prismThemes} from 'prism-react-renderer';
import type {Config} from '@docusaurus/types';
import type * as Preset from '@docusaurus/preset-classic';
import remarkRepoLinks from './plugins/remark-repo-links.mjs';

const REPO = 'https://github.com/vamsiramakrishnan/aiplex';

// The documentation address, in one place. The site deploys to GitHub Pages
// (.github/workflows/deploy-docs.yml). Nothing in the repository shows that a
// custom domain exists (no CNAME file, no DNS notes). If one is added later,
// change these two constants (for example origin 'https://docs.example.com',
// base '/'), add static/CNAME, and update the link block at the bottom of
// README.md, which is the only other place that spells the address out.
const DOCS_ORIGIN = 'https://vamsiramakrishnan.github.io';
const DOCS_BASE_URL = '/aiplex/';

const guideLinks = [
  {label: 'All user guides', to: '/docs/guides'},
  {label: 'Connect your coding tool', to: '/docs/getting-started/connect-client'},
  {label: 'Create a team access point', to: '/docs/guides/access-points'},
  {label: 'Connect models & failover routing', to: '/docs/guides/llmplex'},
  {label: 'Connect MCP tools & pin schemas', to: '/docs/guides/mcplex'},
  {label: 'Share skills & browse Marketplace', to: '/docs/guides/skillsplex'},
  {label: 'Set budgets & track spend', to: '/docs/guides/quotaplex'},
  {label: 'Access policies, hooks & redaction', to: '/docs/guides/policies-and-safety'},
  {label: 'Sign in with SSO & agent identity', to: '/docs/guides/identity'},
  {label: 'Connect & invoke AI agents', to: '/docs/guides/a2aplex'},
  {label: 'Monitor, audit & alerts', to: '/docs/guides/observability-and-audit'},
  {label: 'Console tour', to: '/docs/guides/console'},
];

const referenceLinks = [
  {label: 'Reference overview', to: '/docs/reference'},
  {label: 'CLI reference', to: '/docs/reference/cli'},
  {label: 'SDKs (Go, TypeScript, Python)', to: '/docs/reference/sdk'},
  {label: 'REST API', to: '/docs/api/overview'},
  {label: 'Usage-format coverage', to: '/docs/library/reference/usage-formats/coverage'},
  {label: 'Architecture & deep specs', to: '/docs/library/access-points'},
];

const config: Config = {
  title: 'AIPlex',
  tagline: 'Set AI quotas once. Use them across providers.',
  favicon: 'img/favicon.svg',

  future: {
    v4: true,
    faster: false, // Keep webpack when 3.10 opts v4 sites into Rspack.
  },

  url: DOCS_ORIGIN,
  baseUrl: DOCS_BASE_URL,

  organizationName: 'vamsiramakrishnan',
  projectName: 'aiplex',
  trailingSlash: false,

  onBrokenLinks: 'throw',
  onBrokenAnchors: 'throw',
  markdown: {
    // .md files are plain CommonMark, .mdx files are MDX. The verified docs synced from
    // the repository's docs/ directory contain `<`, `{` and angle-bracket placeholders
    // that MDX would reject, and they must not be rewritten.
    format: 'detect',
    hooks: {
      onBrokenMarkdownLinks: 'throw',
      onBrokenMarkdownImages: 'throw',
    },
  },

  i18n: {
    defaultLocale: 'en',
    locales: ['en'],
  },

  presets: [
    [
      'classic',
      {
        docs: {
          sidebarPath: './sidebars.ts',
          editUrl: `${REPO}/tree/main/docs-site/`,
          showLastUpdateTime: false,
          // Rewrites links from the synced docs/ files to repository source files.
          beforeDefaultRemarkPlugins: [remarkRepoLinks],
        },
        blog: false,
        theme: {
          customCss: './src/css/custom.css',
        },
      } satisfies Preset.Options,
    ],
  ],

  themeConfig: {
    image: 'img/aiplex-social-card.png',
    colorMode: {
      defaultMode: 'light',
      respectPrefersColorScheme: true,
    },
    navbar: {
      logo: {
        alt: 'AIPlex',
        src: 'img/aiplex-logo.svg',
        srcDark: 'img/aiplex-logo-dark.svg',
      },
      items: [
        {
          type: 'doc',
          docId: 'getting-started/index',
          position: 'left',
          label: 'Quickstart',
        },
        {
          type: 'dropdown',
          position: 'left',
          label: 'Guides',
          items: guideLinks,
        },
        {
          type: 'doc',
          docId: 'operations/index',
          position: 'left',
          label: 'Deploy & Operate',
        },
        {
          type: 'dropdown',
          position: 'left',
          label: 'Reference',
          items: referenceLinks,
        },
        {
          href: REPO,
          label: 'GitHub',
          position: 'right',
        },
      ],
    },
    footer: {
      style: 'light',
      links: [
        {
          title: 'Start',
          items: [
            {label: 'Where should I start?', to: '/docs'},
            {label: '5-minute quickstart', to: '/docs/getting-started/local-development'},
            {label: 'Connect your coding tool', to: '/docs/getting-started/connect-client'},
            {label: 'Console tour', to: '/docs/guides/console'},
          ],
        },
        {
          title: 'Guides',
          items: [
            {label: 'Team access points', to: '/docs/guides/access-points'},
            {label: 'Models & failover routing', to: '/docs/guides/llmplex'},
            {label: 'MCP tools & schema pin', to: '/docs/guides/mcplex'},
            {label: 'Budgets & spend limits', to: '/docs/guides/quotaplex'},
            {label: 'Policies, hooks & safety', to: '/docs/guides/policies-and-safety'},
          ],
        },
        {
          title: 'Reference',
          items: [
            {label: 'CLI reference', to: '/docs/reference/cli'},
            {label: 'SDKs (Go, TypeScript, Python)', to: '/docs/reference/sdk'},
            {label: 'REST API', to: '/docs/api/overview'},
            {label: 'Usage-format coverage', to: '/docs/library/reference/usage-formats/coverage'},
          ],
        },
        {
          title: 'Project',
          items: [
            {label: 'GitHub', href: REPO},
            {label: 'Project status', to: '/docs/library/project-status'},
            {label: 'Contributing', to: '/docs/contributing'},
          ],
        },
      ],
      copyright: `Copyright ${new Date().getFullYear()} AIPlex Contributors. Built with Docusaurus.`,
    },
    prism: {
      theme: prismThemes.github,
      darkTheme: prismThemes.dracula,
      additionalLanguages: ['bash', 'go', 'rust', 'rego', 'yaml', 'json', 'toml', 'protobuf'],
    },
    tableOfContents: {
      minHeadingLevel: 2,
      maxHeadingLevel: 4,
    },
  } satisfies Preset.ThemeConfig,
};

export default config;
