# macOS extended ACLs grant rights independently of POSIX mode bits.
aiplex_read_only_acl() {
  listing=$(LC_ALL=C /bin/ls -ldne "$1") || return 1
  printf '%s\n' "$listing" | LC_ALL=C /usr/bin/awk '
    NR == 1 { next }
    {
      # The last access type separates the trustee from its rights. Names
      # supplied by a directory service can themselves contain spaces.
      acl = $0
      sub(/^.* (allow|deny) /, "", acl)
      if (acl == $0) exit 1
      prefix = substr($0, 1, length($0) - length(acl))
      if (prefix ~ / deny $/) next
      n = split(acl, rights, ",")
      for (i = 1; i <= n; i++) {
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", rights[i])
        if (rights[i] !~ /^(list|read|search|execute|readattr|readextattr|readsecurity|file_inherit|directory_inherit|limit_inherit|only_inherit|inherited)$/) exit 1
      }
    }
    END { if (NR == 0) exit 1 }
  '
}
