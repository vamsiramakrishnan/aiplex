import parser from '@typescript-eslint/parser'
import hooks from 'eslint-plugin-react-hooks'
import regexp from 'eslint-plugin-regexp'

export default [
  {
    files: ['src/**/*.{ts,tsx}', 'e2e/**/*.mjs', 'scripts/**/*.mjs'],
    languageOptions: { parser },
    plugins: { 'react-hooks': hooks, regexp },
    rules: {
      'react-hooks/rules-of-hooks': 'error',
      'regexp/no-super-linear-backtracking': 'error',
      'regexp/no-super-linear-move': 'error',
      'no-async-promise-executor': 'error',
      'no-unreachable': 'error',
      'no-unsafe-finally': 'error',
      'no-dupe-else-if': 'error',
      'no-cond-assign': 'error',
      'no-constant-binary-expression': 'error',
    },
  },
]
