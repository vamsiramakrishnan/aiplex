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
    $path = $Binary
    $directory = $false
    while ($true) {
        $attributes = [IO.File]::GetAttributes($path)
        if (($attributes -band [IO.FileAttributes]::ReparsePoint) -or
            (([bool]($attributes -band [IO.FileAttributes]::Directory)) -ne $directory)) {
            throw "Expected an ordinary management path at $path"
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
        if ($descriptor.Owner.Value -notin $trusted -or $null -eq $descriptor.DiscretionaryAcl) {
            throw "Untrusted management path owner or missing DACL at $path"
        }
        foreach ($ace in $descriptor.DiscretionaryAcl) {
            if (($ace.AceFlags -band [Security.AccessControl.AceFlags]::InheritOnly) -or $ace.AceType -eq 'AccessDenied') {
                continue
            }
            if ($ace.AceType -ne 'AccessAllowed' -or
                (($ace.AccessMask -band $write) -and $ace.SecurityIdentifier.Value -notin $trusted)) {
                throw "Untrusted management path permissions at $path"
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
Assert-AIPlexManagementBinary $cli $programFiles ([IO.Path]::GetPathRoot($programFiles))
