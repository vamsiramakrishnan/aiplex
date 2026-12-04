function Assert-AIPlexManagementBinary([string] $Binary, [string] $ProgramFiles, [string] $VolumeRoot) {
    $trusted = @(
        'S-1-5-18',       # SYSTEM
        'S-1-5-32-544',   # BUILTIN\Administrators
        'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464' # TrustedInstaller
    )
    $write = [int]([Security.AccessControl.FileSystemRights]'WriteData,AppendData,WriteExtendedAttributes,WriteAttributes,DeleteSubdirectoriesAndFiles,Delete,ChangePermissions,TakeOwnership')
    $write = $write -bor 0x10000000 -bor 0x40000000 # GENERIC_ALL, GENERIC_WRITE
    $shared = [int]([Security.AccessControl.FileSystemRights]'WriteData,AppendData,WriteExtendedAttributes,WriteAttributes')
    $sections = [Security.AccessControl.AccessControlSections]'Owner,Access'
    $reparse = [int][IO.FileAttributes]::ReparsePoint
    $directoryFlag = [int][IO.FileAttributes]::Directory
    $inheritOnly = [int][Security.AccessControl.AceFlags]::InheritOnly
    $allow = [int][Security.AccessControl.AceType]::AccessAllowed
    $deny = [int][Security.AccessControl.AceType]::AccessDenied
    $path = $Binary
    $directory = $false
    while ($true) {
        $attributes = [int][IO.File]::GetAttributes($path)
        if ((($attributes -band $reparse) -ne 0) -or
            ((($attributes -band $directoryFlag) -ne 0) -ne $directory)) {
            throw [Security.SecurityException]::new("Expected an ordinary management path at $path")
        }
        if ($directory) {
            $item = [IO.DirectoryInfo]::new($path)
        } else {
            $item = [IO.FileInfo]::new($path)
        }
        # Read the descriptor through the runtime. System-context enrollment
        # must work without a profile or any PowerShell module search path.
        if ($PSEdition -eq 'Core') {
            $acl = [IO.FileSystemAclExtensions]::GetAccessControl($item, $sections)
        } else {
            $acl = $item.GetAccessControl($sections)
        }
        $descriptor = [Security.AccessControl.RawSecurityDescriptor]::new($acl.GetSecurityDescriptorBinaryForm(), 0)
        $dacl = $descriptor.get_DiscretionaryAcl()
        if ($descriptor.Owner.Value -notin $trusted -or [object]::ReferenceEquals($dacl, $null)) {
            throw [Security.SecurityException]::new("Untrusted management path owner or missing DACL at $path")
        }
        # Use the CLR indexer. Windows PowerShell 5 can coerce RawAcl to an
        # object array through GenericAcl.CopyTo when asked to enumerate it.
        for ($index = 0; $index -lt $dacl.get_Count(); $index++) {
            $ace = $dacl.get_Item($index)
            $type = [int]$ace.AceType
            if ((([int]$ace.AceFlags -band $inheritOnly) -ne 0) -or $type -eq $deny) {
                continue
            }
            if ($type -ne $allow -or
                ((([int]$ace.AccessMask -band $write) -ne 0) -and $ace.SecurityIdentifier.Value -notin $trusted)) {
                throw [Security.SecurityException]::new("Untrusted management path permissions at $path")
            }
        }
        if ($path -eq $VolumeRoot) { break }
        if ($path -eq $ProgramFiles) {
            # Above Program Files a shared volume may grant creation of new
            # siblings. The existing branch must still be safe from replacement.
            $write = $write -band (-bnot $shared)
        }
        $directory = $true
        $path = [IO.Path]::GetDirectoryName($path)
        if ([string]::IsNullOrEmpty($path)) { throw 'Management binary is outside the expected volume.' }
    }
}

if ([Environment]::Is64BitOperatingSystem -and -not [Environment]::Is64BitProcess) { throw 'Run this script in 64-bit PowerShell.' }
$programFiles = [Environment]::GetFolderPath('ProgramFiles')
if (-not [IO.Path]::IsPathRooted($programFiles)) { throw 'Cannot resolve Program Files.' }
$cli = [IO.Path]::Combine($programFiles, 'AIPlex', 'bin', 'aiplex.exe')
try {
    Assert-AIPlexManagementBinary $cli $programFiles ([IO.Path]::GetPathRoot($programFiles))
} catch [Security.SecurityException] {
    throw
} catch {
    # Include both the failing .NET call and its location in the generated
    # script. Intune can otherwise reduce native failures to a single message.
    throw ("Unable to verify the management binary: {0}`n{1}`n{2}" -f $_.Exception.ToString(), $_.InvocationInfo.PositionMessage, $_.ScriptStackTrace)
}
