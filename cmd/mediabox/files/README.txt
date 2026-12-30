The command mediabox embeds this folder. The module and the native program are not
in Git, so the script that builds the command adds them with "go build -overlay".
Nothing is ever written here. This file is here because Go only embeds a folder
that has a file.
