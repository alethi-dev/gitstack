# Writes testdata/golden/ with Vouch itself (https://github.com/mitchellh/vouch).
# From a Vouch checkout, with this folder mounted at /in and an empty /out:
#   docker run --rm --network none -v <vouch>:/vouch:ro -v <testdata>:/in:ro \
#     -v <out>:/out ghcr.io/nushell/nushell:0.117.0 /in/golden.nu
use /vouch/vouch/file.nu ["from td", "to td"]
use /vouch/vouch/lib.nu [add-user denounce-user remove-user]

def gen [input: string, name: string, op: closure] {
  let out = (open --raw $"/in/($input).td" | from td | do $op | to td)
  $out | save -f $"/out/($input)__($name).td"
}

for input in [sample messy empty comments] {
  gen $input roundtrip {|| $in }
  gen $input add_newuser {|| add-user newuser --default-platform github }
  gen $input add_github_alice_details {|| add-user github:alice --default-platform github --details "reviewed R12" }
  gen $input add_gitstack_alice {|| add-user gitstack:alice --default-platform github }
  gen $input add_uppercase {|| add-user GitHub:NewPerson --default-platform github }
  gen $input denounce_mitchellh {|| denounce-user github:mitchellh spam --default-platform github }
  gen $input denounce_new_noreason {|| denounce-user zz-top --default-platform github }
  gen $input remove_alice {|| remove-user alice --default-platform github }
  gen $input remove_gitstack_bob {|| remove-user gitstack:bob --default-platform github }
}
