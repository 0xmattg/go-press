// ===========================
// Mobile Navigation Toggle
// ===========================
(function () {
    const toggle = document.getElementById('nav-toggle');
    const menu = document.getElementById('primary-nav');

    if (toggle && menu) {
        const setOpen = function (open) {
            toggle.classList.toggle('open', open);
            menu.classList.toggle('open', open);
            toggle.setAttribute('aria-expanded', String(open));
        };
        toggle.addEventListener('click', function () {
            setOpen(!menu.classList.contains('open'));
        });

        // A link closes the menu, unless it heads a submenu: that one unfolds.
        menu.querySelectorAll('a').forEach(function (link) {
            link.addEventListener('click', function () {
                const next = link.nextElementSibling;
                if (next && next.tagName === 'UL') {
                    link.parentElement.classList.toggle('submenu-open');
                    return;
                }
                setOpen(false);
            });
        });
    }
})();

// ===========================
// Desktop Mega Menu Hover Guard
// ===========================
(function () {
    const items = document.querySelectorAll('.nav-item-has-mega');
    if (!items.length) return;

    const nav = document.getElementById('primary-nav');
    const closeDelay = 120;
    let activeItem = null;
    let closeTimer;
    let switchTimer;

    function setSwitching() {
        if (!nav) return;
        nav.classList.add('mega-switching');
        clearTimeout(switchTimer);
        switchTimer = setTimeout(function () {
            nav.classList.remove('mega-switching');
        }, 90);
    }

    function closeActive() {
        clearTimeout(closeTimer);
        if (activeItem) {
            activeItem.classList.remove('mega-open');
            activeItem = null;
        }
    }

    function openMega(item) {
        clearTimeout(closeTimer);

        if (activeItem && activeItem !== item) {
            setSwitching();
            activeItem.classList.remove('mega-open');
        }

        item.classList.add('mega-open');
        activeItem = item;
    }

    function queueClose(item) {
        clearTimeout(closeTimer);
        closeTimer = setTimeout(function () {
            if (activeItem !== item) return;
            closeActive();
        }, closeDelay);
    }

    items.forEach(function (item) {
        const menu = item.querySelector('.product-mega-menu');

        item.addEventListener('mouseenter', function () {
            openMega(item);
        });
        item.addEventListener('mouseleave', function () {
            queueClose(item);
        });
        item.addEventListener('focusin', function () {
            openMega(item);
        });
        item.addEventListener('focusout', function () {
            queueClose(item);
        });

        if (menu) {
            menu.addEventListener('mouseenter', function () {
                openMega(item);
            });
            menu.addEventListener('mouseleave', function () {
                queueClose(item);
            });
        }
    });

    document.addEventListener('keydown', function (event) {
        if (event.key !== 'Escape') return;
        closeActive();
    });
})();

// ===========================
// Hero Slider
// ===========================
(function () {
    const slider = document.getElementById('hero-slider');
    const dotsContainer = document.getElementById('hero-dots');
    if (!slider) return;

    const slides = slider.querySelectorAll('.hero-slide');
    if (slides.length === 0) return;

    const intervalMs = Math.max(1000, parseInt(slider.dataset.intervalMs || '5000', 10) || 5000);
    let currentIndex = 0;
    let interval;

    // Create dots
    slides.forEach(function (_, i) {
        const dot = document.createElement('button');
        dot.className = 'hero-dot' + (i === 0 ? ' active' : '');
        dot.setAttribute('aria-label', 'Go to slide ' + (i + 1));
        dot.addEventListener('click', function () {
            goToSlide(i);
            resetInterval();
        });
        dotsContainer.appendChild(dot);
    });

    function goToSlide(index) {
        slides[currentIndex].classList.remove('active');
        dotsContainer.children[currentIndex].classList.remove('active');
        currentIndex = index;
        slides[currentIndex].classList.add('active');
        dotsContainer.children[currentIndex].classList.add('active');
    }

    function nextSlide() {
        goToSlide((currentIndex + 1) % slides.length);
    }

    function resetInterval() {
        clearInterval(interval);
        interval = setInterval(nextSlide, intervalMs);
    }

    resetInterval();
})();

// ===========================
// Sticky Header Shadow on Scroll
// ===========================
(function () {
    const header = document.getElementById('site-header');
    if (!header) return;
    window.addEventListener('scroll', function () {
        if (window.scrollY > 50) {
            header.classList.add('scrolled');
        } else {
            header.classList.remove('scrolled');
        }
    });
})();

// ===========================
// Scroll to Top Button
// ===========================
(function () {
    const btn = document.getElementById('scroll-top');
    if (!btn) return;

    window.addEventListener('scroll', function () {
        if (window.scrollY > 400) {
            btn.classList.add('visible');
        } else {
            btn.classList.remove('visible');
        }
    });

    btn.addEventListener('click', function () {
        window.scrollTo({ top: 0, behavior: 'smooth' });
    });
})();

// ===========================
// Contact Form Validation
// ===========================
(function () {
    var form = document.getElementById('contact-form');
    if (!form) return;

    form.addEventListener('submit', function (e) {
        var name = form.querySelector('#name');
        var email = form.querySelector('#email');
        var message = form.querySelector('#message');
        var errors = [];

        if (!name.value.trim()) errors.push('Name is required');
        if (!email.value.trim()) {
            errors.push('Email is required');
        } else if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email.value)) {
            errors.push('Please enter a valid email');
        }
        if (!message.value.trim()) errors.push('Message is required');

        if (errors.length > 0) {
            e.preventDefault();
            alert(errors.join('\n'));
        }
    });
})();

// ===========================
// Post Social Sharing
// ===========================
(function () {
    var share = document.querySelector('.post-share');
    if (!share) return;

    share.querySelectorAll('.post-share-platform').forEach(function (link) {
        link.addEventListener('click', function (event) {
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
                return;
            }

            var popup = window.open(
                link.href,
                'gopress-social-share',
                'width=720,height=640,resizable=yes,scrollbars=yes'
            );
            if (popup) {
                event.preventDefault();
                popup.opener = null;
                popup.focus();
            }
        });
    });

    var copyButton = share.querySelector('.post-share-copy');
    var status = share.querySelector('.post-share-status');
    var statusTimer;
    if (!copyButton || !status) return;

    function showStatus(message) {
        window.clearTimeout(statusTimer);
        status.textContent = message;
        status.classList.add('is-visible');
        statusTimer = window.setTimeout(function () {
            status.classList.remove('is-visible');
        }, 2400);
    }

    function fallbackCopy(value) {
        var input = document.createElement('textarea');
        input.value = value;
        input.setAttribute('readonly', '');
        input.style.position = 'fixed';
        input.style.opacity = '0';
        document.body.appendChild(input);
        input.select();
        var copied = document.execCommand('copy');
        document.body.removeChild(input);
        if (!copied) throw new Error('copy command failed');
    }

    copyButton.addEventListener('click', function () {
        var value = copyButton.dataset.shareUrl || window.location.href;
        var onSuccess = function () {
            showStatus(copyButton.dataset.copySuccess || 'Link copied');
        };
        var onError = function () {
            showStatus(copyButton.dataset.copyError || 'Copy failed');
        };

        if (navigator.clipboard && window.isSecureContext) {
            navigator.clipboard.writeText(value).then(onSuccess, function () {
                try {
                    fallbackCopy(value);
                    onSuccess();
                } catch (error) {
                    onError();
                }
            });
            return;
        }

        try {
            fallbackCopy(value);
            onSuccess();
        } catch (error) {
            onError();
        }
    });
})();
