// Lint for the aiplex voice page (cmd/aiplex-cli/voice) and its tests.
// The rule set follows console/eslint.config.js, plus eslint:recommended.
import js from '@eslint/js'
import globals from 'globals'
import regexp from 'eslint-plugin-regexp'

// Run from the repository root (npm run lint does) so that the page sources
// outside this directory are within ESLint's base path.
export default [
  {
    files: ['cmd/aiplex-cli/voice/**/*.js', 'tools/voice/**/*.{js,mjs}'],
    ignores: ['tools/voice/node_modules/**'],
    plugins: { regexp },
    languageOptions: { ecmaVersion: 2024, sourceType: 'module' },
    rules: {
      ...js.configs.recommended.rules,
      'regexp/no-super-linear-backtracking': 'error',
      'regexp/no-super-linear-move': 'error',
      'no-constant-binary-expression': 'error',
      'no-unused-vars': ['error', { caughtErrors: 'none' }],
      eqeqeq: ['error', 'always'],
    },
  },
  {
    files: ['cmd/aiplex-cli/voice/app.js', 'cmd/aiplex-cli/voice/audio.js'],
    languageOptions: { globals: globals.browser },
  },
  {
    files: ['cmd/aiplex-cli/voice/worklet.js'],
    languageOptions: { globals: globals.audioWorklet },
  },
  {
    files: ['tools/voice/**/*.{js,mjs}'],
    languageOptions: { globals: globals.node },
  },
]
