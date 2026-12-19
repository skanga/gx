" Run from the checkout with vim -Nu NONE -n -i NONE -es -S tests/platform/terminal.vim
" Exercise the rendered screen through Vim's terminal emulator, including Tab and resize.
function! s:expect(buf, needle) abort
  for tick in range(100)
    call term_wait(a:buf, 50)
    let rows = map(range(1, 24), 'term_getline(a:buf, v:val)')
    if stridx(join(rows, "\n"), a:needle) >= 0
      return
    endif
  endfor
  throw 'Missing ' . a:needle . "\n" . join(rows, "\n")
endfunction

let s:tmp = tempname()
let s:bin = getcwd() . '/dist/gx'
let s:failed = 0
try
  call mkdir(s:tmp . '/repo', 'p', 0700)
  call mkdir(s:tmp . '/shared space')
  let s:buf = term_start([s:bin, '--instances', '2'], {
        \ 'cwd': s:tmp . '/repo', 'hidden': 1, 'term_rows': 24, 'term_cols': 90,
        \ 'env': {'HOME': s:tmp, 'GX_HOME': s:tmp . '/home', 'GX_AUTO_UPGRADE': '0',
        \ 'GX_PROVIDER': 'chat', 'GX_MODEL': 'fixture', 'GX_API_KEY': 'fixture',
        \ 'GX_TEST_SKIP_ONBOARDING': '1'}})
  call s:expect(s:buf, 'gx 1/2')
  call term_sendkeys(s:buf, "/workspace ad\<Tab>")
  call s:expect(s:buf, '/workspace add')
  call term_setsize(s:buf, 24, 76)
  call s:expect(s:buf, '/workspace add')
  call term_sendkeys(s:buf, "../shared space\<CR>")
  call s:expect(s:buf, 'saved_changed=true')
  call term_sendkeys(s:buf, "/launch\<CR>")
  call s:expect(s:buf, 'gx 3/3')
  call term_sendkeys(s:buf, "/workspace list\<CR>")
  call s:expect(s:buf, 'saved=true')
  call term_sendkeys(s:buf, "/workspace clear\<CR>")
  call s:expect(s:buf, 'additional directories: (none)')
  call term_sendkeys(s:buf, "/quit\<CR>")
  for tick in range(100)
    call term_wait(s:buf, 50)
    if job_status(term_getjob(s:buf)) ==# 'dead'
      break
    endif
  endfor
  if job_info(term_getjob(s:buf)).exitval != 0 || job_status(term_getjob(s:buf)) !=# 'dead'
    throw 'gx failed to exit cleanly'
  endif
catch
  call writefile([v:throwpoint, v:exception], '/dev/stderr')
  let s:failed = 1
finally
  if exists('s:buf') && s:buf > 0 && job_status(term_getjob(s:buf)) ==# 'run'
    call job_stop(term_getjob(s:buf), 'kill')
  endif
  call delete(s:tmp, 'rf')
endtry
if s:failed
  cquit
endif
qa!
